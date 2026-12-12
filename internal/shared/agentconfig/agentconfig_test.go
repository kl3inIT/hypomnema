package agentconfig_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/kl3inIT/hypomnema/internal/shared/agentconfig"
)

// A value with what a format must escape: each file still parses and gives it back as written.
const awkward = "a \"quoted\" \\ name\twith a tab"

// Scenario: omp is given its model on the wire of its subscription: chat and Responses under /v1, Messages at the
// gateway's root; an unknown size is omp's example's.
func TestOmpModelsNamesTheWire(t *testing.T) {
	t.Parallel()

	type file struct {
		Providers map[string]struct {
			BaseURL string `yaml:"baseUrl"`
			APIKey  string `yaml:"apiKey"`
			API     string `yaml:"api"`
			Models  []struct {
				ID            string `yaml:"id"`
				ContextWindow int64  `yaml:"contextWindow"`
				MaxTokens     int64  `yaml:"maxTokens"`
			} `yaml:"models"`
		} `yaml:"providers"`
	}

	for wire, want := range map[string]struct{ api, base string }{
		"":                        {"openai-completions", "https://hyp.example/v1"},
		agentconfig.WireResponses: {"openai-responses", "https://hyp.example/v1"},
		agentconfig.WireMessages:  {"anthropic-messages", "https://hyp.example"},
	} {
		var got file
		require.NoError(t, yaml.Unmarshal([]byte(agentconfig.OmpModels(agentconfig.Gateway{
			URL: "https://hyp.example/v1", Key: awkward, Model: awkward, API: wire,
		})), &got), wire)

		p := got.Providers[agentconfig.ProviderID]
		assert.Equal(t, want.api, p.API, wire)
		assert.Equal(t, want.base, p.BaseURL, wire)
		assert.Equal(t, awkward, p.APIKey)
		require.Len(t, p.Models, 1)
		assert.Equal(t, awkward, p.Models[0].ID)
		assert.Equal(t, agentconfig.DefaultContextWindow, p.Models[0].ContextWindow)
		assert.Equal(t, agentconfig.DefaultMaxOutput, p.Models[0].MaxTokens)
	}
}

// ompThinking is the thinking block of the one model of an omp models.yml.
type ompThinking struct {
	Mode      string            `yaml:"mode"`
	Efforts   []string          `yaml:"efforts"`
	EffortMap map[string]string `yaml:"effortMap"`
}

func ompModelThinking(t *testing.T, g agentconfig.Gateway) *ompThinking {
	t.Helper()

	var got struct {
		Providers map[string]struct {
			Models []struct {
				Reasoning bool         `yaml:"reasoning"`
				Thinking  *ompThinking `yaml:"thinking"`
			} `yaml:"models"`
		} `yaml:"providers"`
	}

	file := agentconfig.OmpModels(g)
	require.NoError(t, yaml.Unmarshal([]byte(file), &got), file)
	models := got.Providers[agentconfig.ProviderID].Models
	require.Len(t, models, 1)

	return models[0].Thinking
}

// Scenario (issue #2661): omp is told the effort levels the gateway gives the model, as omp's docs/models.md declares
// a custom model's thinking, so it clamps a launched level against the model's own ladder rather than one it guesses;
// a level omp has no name for (none) is left out, which leaves a toggle-only model (hy4: none, high) its one level.
// A model whose levels are not known, one that does not reason, and one on Messages, whose mode omp reads from the
// Claude model's generation, get none.
func TestOmpModelsDeclaresTheModelsEfforts(t *testing.T) {
	t.Parallel()

	chat := agentconfig.Gateway{URL: "https://hyp.example/v1", Model: "deepseek", Reasoning: true,
		Efforts: []string{"none", "low", "high", "max"}}

	got := ompModelThinking(t, chat)
	require.NotNil(t, got)
	assert.Equal(t, "effort", got.Mode)
	assert.Equal(t, []string{"low", "high", "max"}, got.Efforts)

	responses := chat
	responses.API, responses.Efforts = agentconfig.WireResponses, []string{"low", "medium", "high", "xhigh"}
	got = ompModelThinking(t, responses)
	require.NotNil(t, got)
	assert.Equal(t, "effort", got.Mode)
	assert.Equal(t, []string{"low", "medium", "high", "xhigh"}, got.Efforts)

	toggle := chat
	toggle.Efforts = []string{"none", "high"}
	got = ompModelThinking(t, toggle)
	require.NotNil(t, got)
	assert.Equal(t, []string{"high"}, got.Efforts, "hy4's one level")

	for name, g := range map[string]agentconfig.Gateway{
		"unknown":          {URL: chat.URL, Model: "m", Reasoning: true},
		"only none":        {URL: chat.URL, Model: "m", Reasoning: true, Efforts: []string{"none"}},
		"no reasoning":     {URL: chat.URL, Model: "m", Efforts: chat.Efforts},
		"Messages' Claude": {URL: chat.URL, Model: "m", Reasoning: true, API: agentconfig.WireMessages, Efforts: chat.Efforts},
	} {
		assert.Nil(t, ompModelThinking(t, g), name)
	}
}

// Scenario (issue #2661, the owner's choice of 2026-12-12): a worker launched at medium on a model whose ladder has no
// medium but has high (DeepSeek and GLM: low, high, max; hy4: high) runs at high, never stepped down to low: omp is
// given thinking.effortMap medium: high, which its clamp follows to a served tier (packages/catalog/src/
// model-thinking.ts clampThinkingLevelForModel; compat/resolve.ts effortAliases, "medium \"high\" on a low/high/max
// ladder"). A ladder with medium, or without high, keeps omp's own clamp.
func TestOmpModelsRunsMediumAtHighOnALadderWithoutIt(t *testing.T) {
	t.Parallel()

	for efforts, want := range map[string]map[string]string{
		"low high max":          {"medium": "high"},
		"none high":             {"medium": "high"},
		"low medium high":       nil,
		"minimal low":           nil,
		"low medium high xhigh": nil,
		"high max":              {"medium": "high"},
	} {
		got := ompModelThinking(t, agentconfig.Gateway{URL: "https://hyp.example/v1", Model: "m", Reasoning: true,
			Efforts: strings.Fields(efforts)})
		require.NotNil(t, got, efforts)
		assert.Equal(t, want, got.EffortMap, efforts)
	}
}

// Scenario: Codex's file is TOML naming the gateway's catalog, and Claude Code's and OpenCode's are JSON; each
// gives back the key and the model as written.
func TestEachFileParses(t *testing.T) {
	t.Parallel()

	g := agentconfig.Gateway{URL: "https://hyp.example/v1", Key: awkward, Model: awkward, ContextWindow: 500000}

	codex := agentconfig.CodexConfig(g)

	var config struct {
		Model          string `toml:"model"`
		ModelProviders map[string]struct {
			ModelCatalogURL string `toml:"model_catalog_url"`
			Token           string `toml:"experimental_bearer_token"`
			Websockets      bool   `toml:"supports_websockets"`
		} `toml:"model_providers"`
	}

	_, err := toml.Decode(codex, &config)
	require.NoError(t, err, codex)
	assert.Equal(t, awkward, config.Model)
	assert.Equal(t, "https://hyp.example/v1/codex/models", config.ModelProviders["hypomnema"].ModelCatalogURL)
	assert.Equal(t, awkward, config.ModelProviders["hypomnema"].Token)
	assert.False(t, config.ModelProviders["hypomnema"].Websockets)

	claude, err := agentconfig.ClaudeSettings(g)
	require.NoError(t, err)

	var settings struct {
		HasCompletedOnboarding bool              `json:"hasCompletedOnboarding"`
		Env                    map[string]string `json:"env"`
	}

	require.NoError(t, json.Unmarshal([]byte(claude), &settings))
	assert.True(t, settings.HasCompletedOnboarding)
	assert.Equal(t, awkward, settings.Env["ANTHROPIC_AUTH_TOKEN"])
	assert.Equal(t, "https://hyp.example", settings.Env["ANTHROPIC_BASE_URL"])
	assert.Equal(t, "500000", settings.Env["CLAUDE_CODE_AUTO_COMPACT_WINDOW"])

	opencode, err := agentconfig.OpencodeFile(g)
	require.NoError(t, err)

	var oc map[string]any
	require.NoError(t, json.Unmarshal([]byte(opencode), &oc))
	assert.Equal(t, "https://opencode.ai/config.json", oc["$schema"])
	assert.Equal(t, "hypomnema/"+awkward, oc["model"])
}

// Scenario: the owner's omp file reads the key's models from the gateway (proxy discovery) and names the chosen one
// as the default; the owner's OpenCode file names every model with its size and the chosen one as the default,
// while a worker's names its one model (issue #907).
func TestTheOwnersFilesNameEveryModel(t *testing.T) {
	t.Parallel()

	g := agentconfig.Gateway{
		URL: "https://hyp.example/v1", Key: awkward, Model: "a/one", ContextWindow: 500000,
		Others: []agentconfig.Model{{ID: "a/one"}, {ID: "b/two", ContextWindow: 200000, MaxOutput: 64000}, {ID: "c/three"}},
	}

	var models struct {
		Providers map[string]struct {
			BaseURL    string `yaml:"baseUrl"`
			APIKey     string `yaml:"apiKey"`
			AuthHeader bool   `yaml:"authHeader"`
			Discovery  struct {
				Type string `yaml:"type"`
			} `yaml:"discovery"`
		} `yaml:"providers"`
	}

	require.NoError(t, yaml.Unmarshal([]byte(agentconfig.OmpDiscovery(g)), &models))
	p := models.Providers[agentconfig.ProviderID]
	assert.Equal(t, "https://hyp.example/v1", p.BaseURL)
	assert.Equal(t, awkward, p.APIKey)
	assert.True(t, p.AuthHeader)
	assert.Equal(t, "proxy", p.Discovery.Type)

	var settings struct {
		ModelRoles map[string]string `yaml:"modelRoles"`
	}

	require.NoError(t, yaml.Unmarshal([]byte(agentconfig.OmpSettings(g)), &settings))
	assert.Equal(t, "hypomnema/a/one", settings.ModelRoles["default"])

	type limit struct {
		Context int64 `json:"context"`
		Output  int64 `json:"output"`
	}

	var oc struct {
		Model     string `json:"model"`
		Providers map[string]struct {
			Models map[string]struct {
				Limit limit `json:"limit"`
			} `json:"models"`
		} `json:"providers"`
	}

	file, err := agentconfig.OpencodeFile(g)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(file), &oc))
	assert.Equal(t, "hypomnema/a/one", oc.Model)
	got := oc.Providers[agentconfig.ProviderID].Models
	assert.Len(t, got, 3)
	assert.Equal(t, limit{500000, agentconfig.DefaultMaxOutput}, got["a/one"].Limit)
	assert.Equal(t, limit{200000, 64000}, got["b/two"].Limit)
	assert.Equal(t, limit{agentconfig.DefaultContextWindow, agentconfig.DefaultMaxOutput}, got["c/three"].Limit)

	g.Others = nil
	file, err = agentconfig.OpencodeFile(g)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(file), &oc))
	assert.Len(t, oc.Providers[agentconfig.ProviderID].Models, 1, "a worker's file names its model alone")
}
