package modelgateway

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// OpenRouter chat (issue #2679): OpenRouter's chat models, served as
// openrouter/<vendor>/<model> under the OpenRouter API keys the owner pastes,
// each an account of runtime openrouter, beside the decision models the same
// keys ask on /v1/systemone (systemone.go). What it does is learned from the
// references:
//
//   - OpenRouter takes OpenAI's chat format at POST /api/v1/chat/completions
//     with a Bearer key (9router-go internal/providers/providers_known.go
//     openrouter chat; OmniRoute
//     open-sse/config/providers/registry/openrouter/index.ts), so the client's
//     body passes on with the model's upstream name;
//   - its free models have a daily request cap of their own
//     (openrouter.ai/docs/api-reference/limits); the gateway prices a model
//     its catalog says is free at 0 (prices.CatalogFree), so a usage row
//     costs nothing, and a provider serving free models only refuses the
//     others before OpenRouter is asked (upstreamFor, issue #2684), and a
//     request whose fallback models (its models field, which OpenRouter
//     tries and bills in turn, openrouter.ai/docs/guides/routing/
//     model-fallbacks) name one that is not free (freeFallbacks);
//   - a 429 carries Retry-After or X-RateLimit-Reset, and the model rests on
//     that key until then, even a day on for the daily free quota, while the
//     key serves its other models (OmniRoute
//     open-sse/services/accountFallback.ts parseResetFromHeaders and
//     lockExactModel; 9router-go internal/handlers/chat/retry_after.go);
//   - a refused key or spent credit rests the whole key (cool); a 401 marks it
//     refused.

// openRouter serves chat from OpenRouter.
type openRouter struct{}

func (openRouter) declared() bool { return false }

func (openRouter) do(ctx context.Context, s *Server, call chatCall) (*http.Response, error) {
	if s.accounts == nil {
		return nil, fmt.Errorf("%w: provider %q has no accounts to run under", ErrNoAccount, call.upstream.Provider)
	}

	if call.upstream.FreeModelsOnly {
		if err := s.svc.freeFallbacks(ctx, call.upstream.Provider, call.req.fields["models"]); err != nil {
			return nil, err
		}
	}

	body, err := call.req.forUpstreamWith(call.upstream.Model, upstreamBodyOptions{keepPromptCacheOptions: true})
	if err != nil {
		return nil, err
	}

	accept := "application/json"
	if call.req.stream {
		accept = "text/event-stream"
	}

	model := call.upstream.Model

	attempt := func(token AccountToken) (*http.Response, error) {
		if resting := s.openRouterModelResting(token, model); resting != nil {
			return resting, nil
		}

		resp, err := s.openRouterPost(ctx, token, body, accept)
		if err != nil {
			return nil, err
		}

		if resp.StatusCode != http.StatusOK {
			return s.openRouterRefused(ctx, token, model, resp), nil
		}

		return whenOpened(ctx, resp, func() { s.accountState.served(token.AccountID) }), nil
	}

	resp, err := s.underModelAccounts(ctx, openRouterRuntime, forModel{}, chatSession(call), nil,
		s.modelReset(model), attempt)
	if err != nil {
		return nil, fmt.Errorf("provider %q: %w", call.upstream.Provider, err)
	}

	return resp, nil
}

// openRouterPost sends a chat body to OpenRouter under a key.
func (s *Server) openRouterPost(
	ctx context.Context, token AccountToken, body []byte, accept string,
) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.openRouterURL+"/chat/completions",
		bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("building the request to OpenRouter: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+token.AccessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "hypomnema/"+platform.Version)

	resp, err := doChatHTTP(s.chatClient(accept == "text/event-stream"), req)
	if err != nil {
		return nil, fmt.Errorf("calling OpenRouter: %w", err)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		s.markTokenRefused(ctx, token)
	}

	return resp, nil
}

// openRouterRefused passes on a request OpenRouter refused, its status and its
// body, and rests the key or the model as the refusal calls for.
func (s *Server) openRouterRefused(
	ctx context.Context, token AccountToken, model string, resp *http.Response,
) *http.Response {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBytes))
	_ = resp.Body.Close()

	now := s.svc.clock.Now()
	code := classifyFailure(resp.StatusCode, providerCodes(body), string(body))
	reset := latestProviderReset(resp.Header, body, now)
	message := providerMessage(body)

	// A 429's X-RateLimit-Reset is kept whole, not cut to maxProviderReset: the free models' daily quota resets
	// at midnight UTC, up to a day on (OmniRoute openrouterFreeWindow.ts:224-246 keeps the header's moment).
	usedUp := code == CoolingUsageLimit || (resp.StatusCode == http.StatusTooManyRequests && reset.After(now))

	until := reset
	if ownersToFix(code) {
		s.cool(ctx, openRouterRuntime, token, resp.StatusCode, usedUp, reset, code, message)
	} else {
		until = s.restFreeModel(ctx, token, model, resp.StatusCode, usedUp, reset, code, message)
	}

	out := &http.Response{
		StatusCode: resp.StatusCode, Header: http.Header{"Content-Type": {resp.Header.Get("Content-Type")}},
		Body: io.NopCloser(bytes.NewReader(body)),
	}

	if out.Header.Get("Content-Type") == "" {
		out.Header.Set("Content-Type", "application/json")
	}

	if until.After(now) {
		out.Header.Set("Retry-After", strconv.Itoa(int(until.Sub(now).Seconds())+1))
	}

	return out
}

// openRouterModelResting is the answer of a key whose model rests after a 429:
// a 429 OpenRouter is not asked for, so the request goes on to the next key;
// nil when the model does not rest.
func (s *Server) openRouterModelResting(token AccountToken, model string) *http.Response {
	now := s.svc.clock.Now()

	until := s.accountState.restsUntil(token.AccountID, model, now)
	if until.IsZero() {
		return nil
	}

	return openAIError(http.StatusTooManyRequests, "rate_limit_error", "model_resting",
		fmt.Sprintf("the OpenRouter key rests for model %s after OpenRouter refused it", model),
		until.Sub(now))
}
