package evalkit

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/prices"
)

// Model is a gateway model as the role routing names it: its provider (and the provider's kind, by which its price is
// looked up), the model and the effort the routing gives it.
type Model struct {
	Provider string `json:"provider"`
	Kind     string `json:"provider_kind,omitempty"`
	Model    string `json:"model"`
	Effort   string `json:"effort,omitempty"`
}

// ID is the model's name at the gateway, `<provider>/<model>`.
func (m Model) ID() string {
	if m.Provider == "" {
		return m.Model
	}

	return m.Provider + "/" + m.Model
}

// ParseModel reads `<provider>/<model>`; the provider's kind is the provider's name with dashes for underscores, as
// the shipped providers are named (claude-subscription is claude_subscription).
func ParseModel(id string) Model {
	provider, model, ok := strings.Cut(id, "/")
	if !ok {
		return Model{Model: id}
	}

	return Model{Provider: provider, Kind: strings.ReplaceAll(provider, "-", "_"), Model: model}
}

// usageOf is a call's usage: the cost the gateway gives (OpenCode's), or else the price book's for the same tokens,
// as the gateway reckons a subscription's requests (prices.Cost; what the tokens would cost at the API).
func usageOf(m Model, u chatUsage) Usage {
	var write1h int
	if u.PromptTokensDetails.CacheCreationTokenDetails != nil {
		write1h = u.PromptTokensDetails.CacheCreationTokenDetails.Ephemeral1hInputTokens
	}

	out := Usage{
		PromptTokens:       u.PromptTokens,
		CompletionTokens:   u.CompletionTokens,
		CachedTokens:       u.PromptTokensDetails.CachedTokens,
		CacheWriteTokens:   u.CacheCreationTokens,
		CacheWrite1hTokens: write1h,
	}
	if u.Cost != nil {
		out.CostUSD = *u.Cost

		return out
	}

	price, ok := prices.Lookup(m.Kind, m.Model)
	if !ok {
		return out
	}

	micros := prices.Cost(price, prices.Tokens{
		Input:        int64(u.PromptTokens),
		CacheRead:    int64(u.PromptTokensDetails.CachedTokens),
		CacheWrite:   int64(u.CacheCreationTokens),
		CacheWrite1h: int64(write1h),
		Output:       int64(u.CompletionTokens),
	})
	out.CostUSD = float64(micros) / 1e6

	return out
}

// Routing is the role routing as `hypomnema roles routing --chains --json` prints it (GET /role-routing/chains).
type Routing struct {
	Roles []struct {
		Role   string `json:"role"`
		Chains []struct {
			Kind    string  `json:"kind"`
			Entries []Model `json:"entries"`
		} `json:"chains"`
	} `json:"roles"`
}

// Models are the models role's chains route to, every kind's, each once in the order first met, with the effort of
// its first entry.
func (r Routing) Models(role string) []Model {
	var out []Model

	seen := map[string]bool{}

	for _, ro := range r.Roles {
		if ro.Role != role {
			continue
		}

		for _, c := range ro.Chains {
			for _, e := range c.Entries {
				if !seen[e.ID()] {
					seen[e.ID()] = true

					out = append(out, e)
				}
			}
		}
	}

	return out
}

// Bot is a Bot as `hypomnema bots list --json` prints it: its model and its fallbacks.
type Bot struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Main      bool     `json:"main"`
	Provider  string   `json:"provider"`
	Model     string   `json:"model"`
	Effort    string   `json:"effort"`
	Fallbacks []string `json:"fallbacks"`
}

// Models are the Bot's model, then its fallbacks, each once.
func (b Bot) Models() []Model {
	first := ParseModel(b.Model)
	if b.Provider != "" {
		first = ParseModel(b.Provider + "/" + b.Model)
	}

	first.Effort = b.Effort

	out := []Model{first}
	seen := map[string]bool{first.ID(): true}

	for _, f := range b.Fallbacks {
		m := ParseModel(f)
		if !seen[m.ID()] {
			seen[m.ID()] = true

			out = append(out, m)
		}
	}

	return out
}

// readJSON reads path, or when path is empty what `hypomnema <args>` prints with this machine's login, into v.
func readJSON(ctx context.Context, path string, v any, args ...string) error {
	var (
		raw []byte
		err error
	)

	if path != "" {
		raw, err = os.ReadFile(path) //nolint:gosec // the file the person running the eval names
	} else {
		//nolint:gosec // fixed command, the person running the eval's own client
		raw, err = exec.CommandContext(ctx, "hypomnema", args...).Output()
	}

	if err != nil {
		return fmt.Errorf("reading %s: %w", strings.Join(append([]string{"hypomnema"}, args...), " "), err)
	}

	return json.Unmarshal(raw, v)
}

// LoadRouting reads the role routing from path, or from `hypomnema roles routing --chains --json` when path is "".
func LoadRouting(ctx context.Context, path string) (Routing, error) {
	var r Routing

	err := readJSON(ctx, path, &r, "roles", "routing", "--chains", "--json")

	return r, err
}

// LoadMainBot reads the main Bot from path, or from `hypomnema bots list --json` when path is "".
func LoadMainBot(ctx context.Context, path string) (Bot, error) {
	var list struct {
		Data []Bot `json:"data"`
	}
	if err := readJSON(ctx, path, &list, "bots", "list", "--json"); err != nil {
		return Bot{}, err
	}

	for _, b := range list.Data {
		if b.Main {
			return b, nil
		}
	}

	return Bot{}, fmt.Errorf("no main Bot among %d", len(list.Data))
}

// LoadBotPersona is the main Bot's own data its prompt is rendered from (its instructions and memory, as the control
// plane gives them to pi), as JSON: the file o.BotPersona, or what `hypomnema bots prompt --json <main Bot>` prints
// with this machine's login. The eval renders it with its checkout's code, so a change to the renderer is measured.
func LoadBotPersona(ctx context.Context, o *Options) ([]byte, error) {
	if o.BotPersona != "" {
		return os.ReadFile(o.BotPersona)
	}

	b, err := LoadMainBot(ctx, o.Bots)
	if err != nil {
		return nil, err
	}

	//nolint:gosec // fixed command, the person running the eval's own client
	raw, err := exec.CommandContext(ctx, "hypomnema", "bots", "prompt", "--json", b.ID).Output()
	if err != nil {
		return nil, fmt.Errorf("reading hypomnema bots prompt --json %s: %w", b.ID, err)
	}

	return raw, nil
}
