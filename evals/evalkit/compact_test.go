package evalkit_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/evals/evalkit"
)

type scriptedChat struct {
	handler func(msgs []evalkit.Message, tools []evalkit.Tool) (evalkit.Message, evalkit.Usage, error)
	sent    [][]evalkit.Message
	tools   [][]evalkit.Tool
}

func (s *scriptedChat) Chat(
	_ context.Context, _ evalkit.Model, msgs []evalkit.Message, tools []evalkit.Tool,
) (evalkit.Message, evalkit.Usage, error) {
	s.sent = append(s.sent, msgs)
	s.tools = append(s.tools, tools)

	return s.handler(msgs, tools)
}

// Scenario (issue #2552): when CompactTrigger is set and the conversation exceeds it, Play issues a single no-tool
// summary request with pi's compaction prompt, replaces the older prefix with the summary while keeping recent turns
// verbatim without splitting a tool call from its result, and records Compactions and SummaryUsage separately.
func TestPlayCompactsWhenTriggerReached(t *testing.T) {
	t.Parallel()

	big := strings.Repeat("alpha beta gamma delta ", 400) // ~9,200 bytes (~2,300 tokens)
	step := 0
	chat := &scriptedChat{
		handler: func(msgs []evalkit.Message, tools []evalkit.Tool) (evalkit.Message, evalkit.Usage, error) {
			step++

			if len(tools) == 0 && len(msgs) == 2 && strings.Contains(msgs[0].Content, "context summarization assistant") {
				return evalkit.Message{
					Role:    "assistant",
					Content: "## Decisions\n- Keep HD-2027-0419\n\n## Exact identifiers\n- HD-2027-0419",
				}, evalkit.Usage{
					PromptTokens: 4000, CompletionTokens: 80, CacheWriteTokens: 4000, CostUSD: 0.0336,
				}, nil
			}

			if step == 1 {
				return callMsg("web_fetch", `{"url":"https://docs.example.com/a"}`),
					evalkit.Usage{PromptTokens: 2500, CompletionTokens: 40, CacheWriteTokens: 2500, CostUSD: 0.0208}, nil
			}

			return evalkit.Message{Role: "assistant", Content: "Done: HD-2027-0419."},
				evalkit.Usage{PromptTokens: 1200, CompletionTokens: 30, CacheWriteTokens: 1200, CostUSD: 0.0102}, nil
		},
	}

	tr, err := evalkit.Play(t.Context(), chat, evalkit.Model{Model: "m"}, evalkit.Scene{
		System: "system rules",
		Turns: []evalkit.Turn{
			{User: "Earlier context with HD-2027-0419: " + big},
			{Assistant: "Noted HD-2027-0419."},
			{User: "Fetch the docs and confirm."},
		},
		Tools:            []evalkit.Tool{{Name: "web_fetch", Parameters: map[string]any{"type": "object"}}},
		Rules:            []evalkit.Rule{{Tool: "web_fetch", Result: "Fetched: " + big}},
		CompactTrigger:   3000,
		KeepRecentTokens: 1500,
	})
	require.NoError(t, err)

	assert.Equal(t, 1, tr.Compactions, "tool result pushed context over trigger once")
	assert.Equal(t, 2, tr.Steps, "summary request does not count as an assistant turn")
	assert.Equal(t, 4000, tr.SummaryUsage.PromptTokens)
	assert.Equal(t, 4000, tr.SummaryUsage.CacheWriteTokens)
	assert.InDelta(t, 0.0336, tr.SummaryUsage.CostUSD, 1e-9)
	assert.Equal(t, 2500+4000+1200, tr.Usage.PromptTokens, "total usage includes summary")
	assert.InDelta(t, 0.0208+0.0336+0.0102, tr.Usage.CostUSD, 1e-9)

	require.Len(t, chat.sent, 3, "step 0, summary request, post-compaction step 1")
	assert.Empty(t, chat.tools[1], "summary request sends no tools")
	assert.Contains(t, chat.sent[1][1].Content, "<conversation>")
	assert.Contains(t, chat.sent[1][1].Content, "HD-2027-0419")

	after := chat.sent[2]
	assert.Equal(t, "system", after[0].Role)
	assert.Equal(t, "user", after[1].Role)
	assert.Contains(t, after[1].Content, "[Context compaction: reference only]")
	assert.Contains(t, after[1].Content, "HD-2027-0419")
	assert.NotEqual(t, "tool", after[2].Role, "kept tail never starts with an orphaned tool result")
}

// Scenario (issue #2552): when CompactTrigger is 0 (default), Play never compacts even on large histories.
func TestPlayDoesNotCompactWhenTriggerDisabled(t *testing.T) {
	t.Parallel()

	big := strings.Repeat("word ", 2000)
	chat := &fakeChat{replies: []evalkit.Message{{Role: "assistant", Content: "ok"}}}

	tr, err := evalkit.Play(t.Context(), chat, evalkit.Model{Model: "m"}, evalkit.Scene{
		System: "rules",
		Turns:  []evalkit.Turn{{User: big}, {Assistant: "seen"}, {User: "now?"}},
	})
	require.NoError(t, err)
	assert.Zero(t, tr.Compactions)
	assert.Zero(t, tr.SummaryUsage.PromptTokens)
	assert.Len(t, chat.sent, 1)
}

// Scenario (issue #2552): Gateway.Chat preserves cache_creation_input_tokens and prices ephemeral_1h_input_tokens at
// Anthropic's 2x input rate ($8/M for Opus 5.5), matching gateway_usage.cost_micros.
func TestGatewayChatPrices1hCacheWrites(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		resp := map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": "ok"}}},
			"usage": map[string]any{
				"prompt_tokens":               1_000_000,
				"completion_tokens":           0,
				"cache_creation_input_tokens": 1_000_000,
				"prompt_tokens_details": map[string]any{
					"cached_tokens": 0,
					"cache_creation_token_details": map[string]any{
						"ephemeral_1h_input_tokens": 1_000_000,
					},
				},
			},
		}
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)

	gw := evalkit.Gateway{URL: srv.URL, Key: "k", HTTP: srv.Client()}
	_, usage, err := gw.Chat(t.Context(), evalkit.ParseModel("claude-subscription/claude-opus-5-5"),
		[]evalkit.Message{{Role: "user", Content: "hi"}}, nil)
	require.NoError(t, err)
	assert.Equal(t, 1_000_000, usage.CacheWriteTokens)
	assert.Equal(t, 1_000_000, usage.CacheWrite1hTokens)
	assert.InDelta(t, 8.0, usage.CostUSD, 1e-6, "Opus 5.5 1h cache write is $8/M")
}
