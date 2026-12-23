package modelgateway_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

// claudeDropped is an answer whose history lost one thinking block to an edit.
var claudeDropped = []string{
	event(`{"type":"message_start","message":{"id":"msg_1","model":"claude-sonnet-5-5","usage":{"input_tokens":12},` +
		`"input_transformations":[{"type":"thinking_dropped","path":"messages.1.content.0",` +
		`"reason":"prefix_binding_mismatch"}]}}`),
	event(`{"type":"content_block_start","index":0,"content_block":{"type":"text"}}`),
	event(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`),
	event(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`),
	event(`{"type":"message_stop"}`),
}

// Scenario: a Bot's pi chats with Claude through the chat route with its own anthropic-beta value. The value reaches
// Claude, Claude's input_transformations reach pi, and the gateway records the thinking blocks Claude dropped on the
// request's usage row (#2528 row 3).
func TestAClaudeChatReturnsAndRecordsDroppedThinking(t *testing.T) {
	t.Parallel()

	for _, streamed := range []bool{true, false} {
		backend, got := claudeBackend(t, stream(claudeDropped...))
		g := newClaudeGateway(t, backend, &accounts{})

		ask := askClaude + `}`
		if streamed {
			ask = askClaude + `,"stream":true,"stream_options":{"include_usage":true}}`
		}

		status, _, body := g.send(t, "/v1/chat/completions", ask,
			"Authorization", "Bearer "+g.key, "Anthropic-Beta", "context-management-2025-06-27")
		require.Equal(t, http.StatusOK, status, body)
		assert.Contains(t, body, `"input_transformations":[{"type":"thinking_dropped","path":"messages.1.content.0",`+
			`"reason":"prefix_binding_mismatch"}]`, "streamed %v", streamed)

		headers, _ := got.last(t)
		assert.Contains(t, headers.Get("Anthropic-Beta"), "context-management-2025-06-27",
			"the caller's beta reaches Claude")

		dropped := g.lastUsage(t).Tokens.ThinkingDropped
		require.NotNil(t, dropped, "streamed %v", streamed)
		assert.EqualValues(t, 1, *dropped, "streamed %v", streamed)
	}
}

// Scenario: a Bot falls back from Claude to another vendor's model. Claude's signed reasoning_details are left out of
// what that model gets, and the rest of the message is passed on as it came (#2528 row 2).
func TestAFallbackToAnotherVendorLeavesClaudesReasoningOut(t *testing.T) {
	t.Parallel()

	upstream, got := provider(t, plain(http.StatusOK, answer))
	g := newChatGateway(t, modelgateway.Config{}, upstream)

	status, _, body := g.call(t, g.key, `{"model":"gpt","messages":[{"role":"user","content":"go"},`+
		`{"role":"assistant","content":"hello","reasoning_details":[`+
		`{"type":"reasoning.text","text":"t","signature":"s","format":"anthropic-claude-v1","model":"claude-opus-5-5"},`+
		`{"type":"reasoning.encrypted","data":"gAAAA","format":"openai-responses-v1","id":"rs_1"}]},`+
		`{"role":"assistant","content":"again","reasoning_details":[`+
		`{"type":"reasoning.text","text":"t","signature":"s","format":"anthropic-claude-v1","model":"claude-opus-5-5"}]},`+
		`{"role":"user","content":"next"}]}`)
	require.Equal(t, http.StatusOK, status, body)

	_, sent := got.last(t)

	var request struct {
		Messages []map[string]json.RawMessage `json:"messages"`
	}
	require.NoError(t, json.Unmarshal([]byte(sent), &request))
	require.Len(t, request.Messages, 4)
	assert.JSONEq(t, `[{"type":"reasoning.encrypted","data":"gAAAA","format":"openai-responses-v1","id":"rs_1"}]`,
		string(request.Messages[1]["reasoning_details"]), "another vendor's entry is passed on")
	assert.NotContains(t, request.Messages[2], "reasoning_details", "a list left empty is removed")
	assert.JSONEq(t, `"again"`, string(request.Messages[2]["content"]))
}

// Scenario: pi streams without stream_options, so the gateway drops the usage-only frame. Claude's
// input_transformations still reach pi, on the frame that ends the answer (#2528 row 3).
func TestAStreamWithoutUsageStillReturnsTransformations(t *testing.T) {
	t.Parallel()

	backend, _ := claudeBackend(t, stream(claudeDropped...))
	g := newClaudeGateway(t, backend, &accounts{})

	status, _, body := g.send(t, "/v1/chat/completions", askClaude+`,"stream":true}`, "Authorization", "Bearer "+g.key)
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, `"input_transformations":[{"type":"thinking_dropped","path":"messages.1.content.0",`+
		`"reason":"prefix_binding_mismatch"}]`)
	assert.NotContains(t, body, `"choices":[]`, "the usage frame stays the caller's to ask for")
}

// Scenario: a caller sends its betas as several anthropic-beta lines, which Anthropic reads as one comma-separated
// list. Every value reaches Claude (#2528 row 3).
func TestEveryAnthropicBetaLineIsForwarded(t *testing.T) {
	t.Parallel()

	backend, got := claudeBackend(t, stream(claudeDropped...))
	g := newClaudeGateway(t, backend, &accounts{})

	status, _, body := g.send(t, "/v1/chat/completions", askClaude+`}`, "Authorization", "Bearer "+g.key,
		"Anthropic-Beta", "skills-2025-10-02", "Anthropic-Beta", "files-api-2025-04-14")
	require.Equal(t, http.StatusOK, status, body)

	headers, _ := got.last(t)
	assert.Contains(t, headers.Get("Anthropic-Beta"), "skills-2025-10-02")
	assert.Contains(t, headers.Get("Anthropic-Beta"), "files-api-2025-04-14")
}

// Scenario: a Bot runs on Opus 5.6 or Sonnet 5.6 over either route pi speaks to the gateway. Claude is asked to drop
// thinking bound to another prefix, with the beta that allows it, and the request is priced (issue #2890).
func TestABotOnClaude56DropsStaleThinkingAndIsPriced(t *testing.T) {
	t.Parallel()

	for _, model := range []string{"claude-opus-5-6", "claude-sonnet-5-6"} {
		for path, ask := range map[string]string{
			"/v1/chat/completions": askClaude + `}`,
			"/v1/messages":         `{"model":"sol","max_tokens":64,"messages":[{"role":"user","content":"hi"}],"stream":true}`,
		} {
			t.Run(model+path, func(t *testing.T) {
				t.Parallel()

				backend, got := claudeBackend(t, stream(claudeDropped...))
				g := newClaudeGateway(t, backend, &accounts{})
				_, err := g.svc.ApplyModel(t.Context(),
					"name: sol\ntargets:\n  - {provider: claude-subscription, model: "+model+"}\n")
				require.NoError(t, err)

				status, _, body := g.send(t, path, ask, "Authorization", "Bearer "+g.key)
				require.Equal(t, http.StatusOK, status, body)

				headers, sent := got.last(t)
				assert.Contains(t, headers.Get("Anthropic-Beta"), "thinking-binding-controls-2026-08-01")

				var request struct {
					Thinking json.RawMessage `json:"thinking"`
				}
				require.NoError(t, json.Unmarshal([]byte(sent), &request))
				assert.JSONEq(t, `{"type":"adaptive","block_binding":{"prefix_mismatch_behavior":"drop_block"}}`,
					string(request.Thinking))
				assert.Equal(t, model, g.lastUsage(t).PricedModel)
			})
		}
	}
}
