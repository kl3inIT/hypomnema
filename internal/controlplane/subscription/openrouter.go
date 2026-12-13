package subscription

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/prices"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// OpenRouter (issues #1216, #2679): an API key the owner pastes (`accounts add openrouter <label> --token -`, or the
// Models page), each key an account as an OpenCode Go key is, with no login and nothing to refresh: 9Router keeps one
// OpenRouter connection with its API key (open-sse/providers/registry/openrouter.js, authType apikey) and OmniRoute
// looks up the openrouter connection's key for its decisions (open-sse/config/systemOneRegistry.ts). The model gateway
// serves its chat models on /v1/chat/completions and asks its decision models on /v1/systemone. What it reads is
// learned from the references (issue #2679):
//
//   - the model list is GET /api/v1/models, each row's id, name and context length, the text-output models among
//     them served as chat (9router-go internal/providers/provider_registry.go:786 ModelsFetcher); whether one is
//     free is the row's own say, read by prices.CatalogFree (issue #2684);
//   - the limits are GET /api/v1/key, whose free_model_daily_requests names the daily requests to free models, used
//     and limit (OpenRouter's schema of GET /api/v1/key, openrouter.ai/docs/api/api-reference/api-keys/
//     get-current-api-key; OmniRoute open-sse/services/openrouterQuotaFetcher.ts:145-160 reads the same call for
//     the key's credits). The window starts again at midnight UTC (openrouter.ai/docs/api-reference/limits).

// OpenRouterRuntime is the runtime of an OpenRouter key's account (orchestration.OpenRouterRuntime).
const OpenRouterRuntime = orchestration.OpenRouterRuntime

// openRouterBase is OpenRouter's API root: models at /models, the key at /key (9Router
// providers/registry/openrouter.js; the design's live check of 2026-12-02).
const openRouterBase = "https://openrouter.ai/api/v1"

// OpenRouter is the Vendor for OpenRouter API keys.
type OpenRouter struct {
	// base is OpenRouter's origin; a test names its own.
	base   string
	client *http.Client
	clock  platform.Clock
}

// NewOpenRouter returns the Vendor for OpenRouter API keys.
func NewOpenRouter() *OpenRouter { return NewOpenRouterAt("", platform.SystemClock{}) }

// NewOpenRouterAt returns the Vendor for OpenRouter API keys at base, empty for openrouter.ai.
func NewOpenRouterAt(base string, clock platform.Clock) *OpenRouter {
	if clock == nil {
		clock = platform.SystemClock{}
	}

	if base == "" {
		base = openRouterBase
	}

	return &OpenRouter{base: strings.TrimRight(base, "/"), client: &http.Client{Timeout: limitsTimeout}, clock: clock}
}

// Runtime implements Vendor.
func (*OpenRouter) Runtime() string { return OpenRouterRuntime }

// RefreshLead implements Vendor: a key does not end.
func (*OpenRouter) RefreshLead() time.Duration { return 0 }

// RefreshSpacing implements Vendor.
func (*OpenRouter) RefreshSpacing() time.Duration { return 0 }

// Begin implements Vendor: the account is a key the owner pastes, never a login.
func (*OpenRouter) Begin(context.Context) (*Attempt, error) {
	return nil, fmt.Errorf("%w: an OpenRouter account is an API key; add it with `accounts add %s <label> --token -`",
		ErrUnknownVendor, OpenRouterRuntime)
}

// Refresh implements Vendor: a key has nothing to refresh.
func (*OpenRouter) Refresh(context.Context, vault.Payload) (vault.Refreshed, error) {
	return vault.Refreshed{}, fmt.Errorf("an OpenRouter key is not refreshed")
}

// Identify implements Vendor: a key names nobody.
func (*OpenRouter) Identify(context.Context, vault.Payload) (Identity, error) { return Identity{}, nil }

// header is what each call to OpenRouter carries: the key and the gateway's name.
func (o *OpenRouter) header(token Token) http.Header {
	header := http.Header{}
	header.Set("Authorization", "Bearer "+token.AccessToken)
	header.Set("User-Agent", "hypomnema/"+platform.Version)

	return header
}

// openRouterModel is one row of OpenRouter's model list.
type openRouterModel struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	ContextLength int64  `json:"context_length"`
	Architecture  struct {
		OutputModalities []string `json:"output_modalities"`
	} `json:"architecture"`
	TopProvider struct {
		MaxCompletionTokens int64 `json:"max_completion_tokens"`
	} `json:"top_provider"`
}

// Models implements ModelLister with OpenRouter's list: the text-output models, each free as its row says.
func (o *OpenRouter) Models(ctx context.Context, token Token) ([]ServedModel, error) {
	var answer struct {
		Data []json.RawMessage `json:"data"`
	}

	if err := getModels(ctx, o.client, o.base+"/models", o.header(token), &answer); err != nil {
		return nil, err
	}

	models := []ServedModel{}

	for _, row := range answer.Data {
		var m openRouterModel
		if json.Unmarshal(row, &m) != nil || m.ID == "" || !m.textOutput() {
			continue
		}

		models = append(models, ServedModel{
			Name: m.ID, Remaining: -1, Window: m.ContextLength, Output: m.TopProvider.MaxCompletionTokens,
			Wire: WireChat, Free: prices.CatalogFree(row), DisplayName: m.Name,
		})
	}

	return sortedModels(models), nil
}

// textOutput says OpenRouter lists the model with text output; a row that names no output modality is taken as one.
func (m openRouterModel) textOutput() bool {
	if len(m.Architecture.OutputModalities) == 0 {
		return true
	}

	for _, modality := range m.Architecture.OutputModalities {
		if modality == "text" {
			return true
		}
	}

	return false
}

// openRouterFreeDaily is the free_model_daily_requests of an OpenRouter key: the daily requests to free models.
type openRouterFreeDaily struct {
	Limit     *float64 `json:"limit"`
	Remaining *float64 `json:"remaining"`
	Used      *float64 `json:"used"`
}

// Limits implements LimitReader with OpenRouter's key call: the free models' daily requests, from midnight UTC.
func (o *OpenRouter) Limits(ctx context.Context, token Token) ([]Window, error) {
	body, err := getLimits(ctx, o.client, o.base+"/key", o.header(token))
	if err != nil {
		return nil, err
	}

	return openRouterWindows(body, o.clock.Now())
}

// openRouterWindows reads the free models' daily requests as a window. A key whose answer has none (no free daily
// allowance) has no window.
func openRouterWindows(body []byte, now time.Time) ([]Window, error) {
	var answer struct {
		Data struct {
			FreeModelDailyRequests *openRouterFreeDaily `json:"free_model_daily_requests"`
		} `json:"data"`
	}

	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, fmt.Errorf("reading OpenRouter's key: %w", err)
	}

	daily := answer.Data.FreeModelDailyRequests
	if daily == nil || daily.Limit == nil {
		return nil, ErrNoLimits
	}

	if *daily.Limit <= 0 {
		return []Window{{Name: WindowDay, UsedPercent: 100, ResetsAt: openRouterDayEnd(now)}}, nil
	}

	used := *daily.Limit
	switch {
	case daily.Used != nil:
		used = *daily.Used
	case daily.Remaining != nil:
		used = *daily.Limit - *daily.Remaining
	}

	return []Window{{
		Name:        WindowDay,
		UsedPercent: percent(used / *daily.Limit * 100),
		ResetsAt:    openRouterDayEnd(now),
	}}, nil
}

// openRouterDayEnd is when OpenRouter's daily free allowance starts again: midnight UTC after now.
func openRouterDayEnd(now time.Time) time.Time {
	day := now.UTC().Truncate(24 * time.Hour)

	return day.Add(24 * time.Hour)
}
