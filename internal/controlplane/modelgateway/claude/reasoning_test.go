package claude_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/claude"
)

// answerWithThinking streams one Opus answer: a summarized thinking block with its signature, a redacted block, text
// and a tool call, as the Messages API sends them, and returns the chat chunks and the stream.
func answerWithThinking(t *testing.T) ([]map[string]any, *claude.Stream) {
	t.Helper()

	s := claude.NewStream("chatcmpl-1", 1700000000, "bot-model", claude.Names{})

	var chunks []map[string]any

	for _, payload := range []string{
		`{"type":"message_start","message":{"id":"msg_1","model":"claude-opus-5-5","input_transformations":[],` +
			`"usage":{"input_tokens":12}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"first "}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"thought"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig-1"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"redacted_thinking","data":"opaque-1"}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"hello"}}`,
		`{"type":"content_block_start","index":3,"content_block":{"type":"tool_use","id":"toolu_1","name":"read"}}`,
		`{"type":"content_block_delta","index":3,"delta":{"type":"input_json_delta","partial_json":"{}"}}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}`,
		`{"type":"message_stop"}`,
	} {
		for _, raw := range s.Event([]byte(payload)) {
			var chunk map[string]any
			require.NoError(t, json.Unmarshal(raw, &chunk))
			chunks = append(chunks, chunk)
		}
	}

	return chunks, s
}

// streamedDetails gathers the reasoning_details entries of every chunk, in order.
func streamedDetails(chunks []map[string]any) []map[string]any {
	var out []map[string]any

	for _, c := range chunks {
		choices, _ := c["choices"].([]any)
		for _, ch := range choices {
			delta, _ := ch.(map[string]any)["delta"].(map[string]any)
			details, _ := delta["reasoning_details"].([]any)

			for _, d := range details {
				if entry, ok := d.(map[string]any); ok {
					out = append(out, entry)
				}
			}
		}
	}

	return out
}

// Scenario: a streamed thinking block becomes reasoning_details entries carrying its text and its signature, and a
// redacted block an encrypted entry with its data, in OpenRouter's shape that pi keeps and sends back (#2528). The
// text still streams as reasoning_content for a client that shows it.
func TestAStreamedThinkingBlockBecomesAReasoningDetailWithItsSignature(t *testing.T) {
	t.Parallel()

	chunks, s := answerWithThinking(t)

	assert.True(t, hasDelta(chunks, "reasoning_content", "first "), "the thinking text still streams")

	details := streamedDetails(chunks)
	require.Len(t, details, 4, "two text deltas, the signature, the redacted block")

	for _, d := range details[:3] {
		assert.Equal(t, "reasoning.text", d["type"])
		assert.Equal(t, "anthropic-claude-v1", d["format"])
		assert.Equal(t, "claude-opus-5-5", d["model"], "the model that produced the block")
		assert.EqualValues(t, 0, d["index"])
	}

	assert.Equal(t, "first ", details[0]["text"])
	assert.Equal(t, "sig-1", details[2]["signature"])
	assert.Equal(t, map[string]any{
		"type": "reasoning.encrypted", "data": "opaque-1", "format": "anthropic-claude-v1",
		"model": "claude-opus-5-5", "index": 1.0,
	}, details[3])

	// The whole answer, for a client that did not stream, carries one entry per block.
	var completion struct {
		Choices []struct {
			Message struct {
				ReasoningDetails []map[string]any `json:"reasoning_details"`
			} `json:"message"`
		} `json:"choices"`
	}
	require.NoError(t, json.Unmarshal(s.Completion(), &completion))
	require.Len(t, completion.Choices, 1)
	assert.Equal(t, []map[string]any{
		{
			"type": "reasoning.text", "text": "first thought", "signature": "sig-1", "format": "anthropic-claude-v1",
			"model": "claude-opus-5-5", "index": 0.0,
		},
		{
			"type": "reasoning.encrypted", "data": "opaque-1", "format": "anthropic-claude-v1",
			"model": "claude-opus-5-5", "index": 1.0,
		},
	}, completion.Choices[0].Message.ReasoningDetails)
}

// opusFormat marks a reasoning_details entry as a block Claude Opus 5.5 produced.
const opusFormat = `"format":"anthropic-claude-v1","model":"claude-opus-5-5"`

// buildOpus translates a chat body for Claude Opus 5.5 under an account, as the chat route does.
func buildOpus(t *testing.T, messages string) map[string]any {
	t.Helper()

	chat := `{"model":"m","messages":[` + messages + `]}`
	built, err := claude.BuildRequest([]byte(chat), claude.Options{Model: "claude-opus-5-5", Token: "tok"})
	require.NoError(t, err)

	return decode(t, built)
}

// Scenario: the reasoning_details of an assistant message become the same thinking blocks, in the same order,
// before the turn's text and tool calls, so Claude reads its earlier reasoning again (#2528).
func TestReasoningDetailsBecomeTheSameBlocksInOrder(t *testing.T) {
	t.Parallel()

	body := buildOpus(t, `{"role":"user","content":"go"},
		{"role":"assistant","content":"hello","reasoning_content":"first thought second",
		 "reasoning_details":[
			{"type":"reasoning.text","text":"first thought","signature":"sig-1",`+opusFormat+`,"index":0},
			{"type":"reasoning.encrypted","data":"opaque-1",`+opusFormat+`,"index":1},
			{"type":"reasoning.text","text":"","signature":"sig-2",`+opusFormat+`,"index":2}],
		 "tool_calls":[{"id":"toolu_1","type":"function","function":{"name":"read","arguments":"{}"}}]},
		{"role":"tool","tool_call_id":"toolu_1","content":"ok"}`)

	blocks := blocksOfMessage(t, body, 1)
	require.Len(t, blocks, 5)
	assert.Equal(t, map[string]any{"type": "thinking", "thinking": "first thought", "signature": "sig-1"}, blocks[0])
	assert.Equal(t, map[string]any{"type": "redacted_thinking", "data": "opaque-1"}, blocks[1])
	assert.Equal(t, map[string]any{"type": "thinking", "thinking": "", "signature": "sig-2"}, blocks[2])
	assert.Equal(t, "text", blocks[3]["type"])
	assert.Equal(t, "tool_use", blocks[4]["type"])
}

// Scenario: an entry Claude could not verify is left out, not sent: one without a signature, one in another vendor's
// format, and one another model produced (a fallback back to Claude sends only this model's blocks; #2528 rows 1-2).
// reasoning_content alone never becomes a block.
func TestUnsignedAndOtherVendorReasoningIsDropped(t *testing.T) {
	t.Parallel()

	body := buildOpus(t, `{"role":"user","content":"go"},
		{"role":"assistant","content":"hello","reasoning_content":"plain text reasoning",
		 "reasoning_details":[
			{"type":"reasoning.text","text":"unsigned",`+opusFormat+`},
			{"type":"reasoning.text","text":"empty sig","signature":"",`+opusFormat+`},
			{"type":"reasoning.encrypted","data":"gAAAA","format":"openai-responses-v1","id":"rs_1"},
			{"type":"reasoning.text","text":"gemini","signature":"g-sig","format":"google-gemini-v1"},
			{"type":"reasoning.text","text":"fable's","signature":"f-sig",`+
		`"format":"anthropic-claude-v1","model":"claude-fable-5-2"},
			{"type":"reasoning.encrypted","data":"",`+opusFormat+`},
			{"type":"reasoning.summary","summary":"s",`+opusFormat+`}]},
		{"role":"user","content":"next"}`)

	blocks := blocksOfMessage(t, body, 1)
	require.Len(t, blocks, 1)
	assert.Equal(t, map[string]any{"type": "text", "text": "hello"}, blocks[0])
}

// Scenario: a redacted block's data streams out and comes back as the same redacted_thinking block, byte for byte.
func TestRedactedThinkingRoundTrips(t *testing.T) {
	t.Parallel()

	_, s := answerWithThinking(t)

	var completion struct {
		Choices []struct {
			Message json.RawMessage `json:"message"`
		} `json:"choices"`
	}
	require.NoError(t, json.Unmarshal(s.Completion(), &completion))
	require.Len(t, completion.Choices, 1)

	body := buildOpus(t, `{"role":"user","content":"go"},`+string(completion.Choices[0].Message)+`,
		{"role":"tool","tool_call_id":"toolu_1","content":"ok"}`)

	blocks := blocksOfMessage(t, body, 1)
	require.GreaterOrEqual(t, len(blocks), 2)
	assert.Equal(t, map[string]any{"type": "thinking", "thinking": "first thought", "signature": "sig-1"}, blocks[0])
	assert.Equal(t, map[string]any{"type": "redacted_thinking", "data": "opaque-1"}, blocks[1])
}

// Scenario: the caller's thinking.block_binding reaches Claude unchanged with the beta that allows it, and the
// caller's own anthropic-beta values are forwarded (#2528 row 3).
func TestTheCallersBlockBindingAndBetasAreForwarded(t *testing.T) {
	t.Parallel()

	chat := `{"model":"m","reasoning_effort":"high","messages":[{"role":"user","content":"go"}],` +
		`"thinking":{"block_binding":{"prefix_mismatch_behavior":"error"}}}`
	built, err := claude.BuildRequest([]byte(chat), claude.Options{
		Model: "claude-opus-5-5", Token: "tok", Betas: "context-management-2025-06-27",
	})
	require.NoError(t, err)

	thinking, ok := decode(t, built)["thinking"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, map[string]any{"prefix_mismatch_behavior": "error"}, thinking["block_binding"])
	assert.Equal(t, "adaptive", thinking["type"])
	assert.Contains(t, built.Wire.Headers["Anthropic-Beta"], "thinking-binding-controls-2026-08-01")
	assert.Contains(t, built.Wire.Headers["Anthropic-Beta"], "context-management-2025-06-27")
}

// Scenario: Claude's input_transformations come back to the caller on the finish chunk and the whole answer, and the
// usage counts the thinking blocks it dropped, which the gateway records (#2528 row 3).
func TestInputTransformationsReturnToTheCaller(t *testing.T) {
	t.Parallel()

	s := claude.NewStream("chatcmpl-1", 1700000000, "bot-model", claude.Names{})

	var last, finish map[string]any

	for _, payload := range []string{
		`{"type":"message_start","message":{"id":"msg_1","model":"claude-opus-5-5","usage":{"input_tokens":12},` +
			`"input_transformations":[{"type":"thinking_dropped","path":"messages.1.content.0",` +
			`"reason":"prefix_binding_mismatch"},{"type":"thinking_dropped","path":"messages.3.content.0",` +
			`"reason":"prefix_binding_mismatch"}]}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`,
	} {
		for _, raw := range s.Event([]byte(payload)) {
			last = nil
			require.NoError(t, json.Unmarshal(raw, &last))

			if choices, _ := last["choices"].([]any); len(choices) > 0 {
				if choice, _ := choices[0].(map[string]any); choice["finish_reason"] != nil {
					finish = last
				}
			}
		}
	}

	transformations, ok := finish["input_transformations"].([]any)
	require.True(t, ok, "the finish chunk carries input_transformations")
	assert.Len(t, transformations, 2)
	usage, ok := last["usage"].(map[string]any)
	require.True(t, ok)
	assert.EqualValues(t, 2, usage["thinking_dropped"])

	// A history kept whole counts none, which the meter records as 0, not as no report.
	cleanChunks, _ := answerWithThinking(t)
	cleanUsage, ok := cleanChunks[len(cleanChunks)-1]["usage"].(map[string]any)
	require.True(t, ok)
	assert.EqualValues(t, 0, cleanUsage["thinking_dropped"])

	var completion map[string]any
	require.NoError(t, json.Unmarshal(s.Completion(), &completion))
	assert.Len(t, completion["input_transformations"], 2)

	// An answer whose history was kept whole returns an empty list, not none.
	_, clean := answerWithThinking(t)
	require.NoError(t, json.Unmarshal(clean.Completion(), &completion))
	assert.Equal(t, []any{}, completion["input_transformations"])
}

// Scenario: a target names a Claude alias and Claude answers with the snapshot it resolved to
// (claude-haiku-4-5 → claude-haiku-4-5-20251001). The thinking that snapshot wrote is the alias's own and comes back.
func TestAnAliasKeepsTheThinkingOfItsSnapshot(t *testing.T) {
	t.Parallel()

	chat := `{"model":"m","messages":[{"role":"user","content":"go"},
		{"role":"assistant","content":"hello","reasoning_details":[
			{"type":"reasoning.text","text":"t","signature":"sig-1","format":"anthropic-claude-v1",` +
		`"model":"claude-haiku-4-5-20251001"},
			{"type":"reasoning.text","text":"o","signature":"sig-2","format":"anthropic-claude-v1",` +
		`"model":"claude-haiku-4-6-20260101"}]},
		{"role":"user","content":"next"}]}`
	built, err := claude.BuildRequest([]byte(chat), claude.Options{Model: "claude-haiku-4-5", Token: "tok"})
	require.NoError(t, err)

	blocks := blocksOfMessage(t, decode(t, built), 1)
	require.Len(t, blocks, 2)
	assert.Equal(t, map[string]any{"type": "thinking", "thinking": "t", "signature": "sig-1"}, blocks[0])
	assert.Equal(t, "text", blocks[1]["type"])
}

// Scenario: two dated snapshots share a base name. A request naming one snapshot never gets the other's blocks; only
// an alias stands for the snapshot it resolved to.
func TestADatedSnapshotDoesNotTakeAnotherSnapshotsThinking(t *testing.T) {
	t.Parallel()

	chat := `{"model":"m","messages":[{"role":"user","content":"go"},
		{"role":"assistant","content":"hello","reasoning_details":[
			{"type":"reasoning.text","text":"old","signature":"older-sig","format":"anthropic-claude-v1",` +
		`"model":"claude-haiku-4-5-20251001"},
			{"type":"reasoning.text","text":"new","signature":"newer-sig","format":"anthropic-claude-v1",` +
		`"model":"claude-haiku-4-5-20251002"}]},
		{"role":"user","content":"next"}]}`
	built, err := claude.BuildRequest([]byte(chat), claude.Options{Model: "claude-haiku-4-5-20251002", Token: "tok"})
	require.NoError(t, err)

	blocks := blocksOfMessage(t, decode(t, built), 1)
	require.Len(t, blocks, 2)
	assert.Equal(t, map[string]any{"type": "thinking", "thinking": "new", "signature": "newer-sig"}, blocks[0])
	assert.Equal(t, "text", blocks[1]["type"])
}

const bindingBeta = "thinking-binding-controls-2026-08-01"

// Scenario: a Bot on Opus 5.6 or Sonnet 5.6 changes its history. Those models refuse a changed prefix with a 400, so
// the chat route asks Claude to drop the thinking blocks it can no longer check, whatever reasoning pi asked for. A
// caller's own block_binding wins, and other models are sent what they were before (issue #2890).
func TestAChatOn56DropsThinkingBoundToAnotherPrefix(t *testing.T) {
	t.Parallel()

	drop := map[string]any{"prefix_mismatch_behavior": "drop_block"}

	for _, tc := range []struct {
		name, model, fields string
		want                any
	}{
		{"opus, no reasoning asked", "claude-opus-5-6", ``, drop},
		{"sonnet, no reasoning asked", "claude-sonnet-5-6", ``, drop},
		{"opus, reasoning asked", "claude-opus-5-6", `,"reasoning_effort":"high"`, drop},
		{"sonnet, reasoning asked", "claude-sonnet-5-6", `,"reasoning_effort":"high"`, drop},
		{"a null binding is none", "claude-opus-5-6", `,"thinking":{"block_binding":null}`, drop},
		{"opus, the caller's own", "claude-opus-5-6",
			`,"thinking":{"block_binding":{"prefix_mismatch_behavior":"error"}}`,
			map[string]any{"prefix_mismatch_behavior": "error"}},
		{"sonnet, the caller's own", "claude-sonnet-5-6",
			`,"thinking":{"block_binding":{"prefix_mismatch_behavior":"error"}}`,
			map[string]any{"prefix_mismatch_behavior": "error"}},
		{"opus 5.5 is left as it was", "claude-opus-5-5", `,"reasoning_effort":"high"`, nil},
		{"sonnet 5.5 is left as it was", "claude-sonnet-5-5", `,"reasoning_effort":"high"`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			built, err := claude.BuildRequest(
				[]byte(`{"model":"m","messages":[{"role":"user","content":"go"}]`+tc.fields+`}`),
				claude.Options{Model: tc.model, Token: "tok"})
			require.NoError(t, err)

			thinking, _ := decode(t, built)["thinking"].(map[string]any)
			assert.Equal(t, tc.want, thinking["block_binding"])

			if tc.want != nil {
				assert.Equal(t, "adaptive", thinking["type"])
				assert.Contains(t, built.Wire.Headers["Anthropic-Beta"], bindingBeta)
			}
		})
	}
}

// Scenario: another Messages API (OpenCode Go) serves the model. The gateway sends it no beta header, without which
// block_binding is refused, so it adds none (issue #2890).
func TestAPlainRequestGetsNoBlockBinding(t *testing.T) {
	t.Parallel()

	built, err := claude.BuildRequest([]byte(`{"model":"m","messages":[{"role":"user","content":"go"}]}`),
		claude.Options{Model: "claude-opus-5-6", Plain: true})
	require.NoError(t, err)
	assert.NotContains(t, string(built.Body), "block_binding")
}

// Scenario: pi speaks Messages to the gateway for a Bot without fallbacks. On 5.6 its body gets the same default as
// the chat route's; a caller's own value, a thinking mode that refuses block_binding, another model, a count of
// tokens and Claude Code's own body are passed as they came (issue #2890).
func TestAMessagesRequestOn56DropsThinkingBoundToAnotherPrefix(t *testing.T) {
	t.Parallel()

	const dropped = `{"type":"adaptive","block_binding":{"prefix_mismatch_behavior":"drop_block"}}`

	bot := claude.PassOptions{Token: "tok", Disguise: true}

	for _, tc := range []struct {
		name, model, thinking string
		opt                   claude.PassOptions
		want                  string
	}{
		{"opus, no thinking field", "claude-opus-5-6", ``, bot, dropped},
		{"sonnet, no thinking field", "claude-sonnet-5-6", ``, bot, dropped},
		{"opus, adaptive", "claude-opus-5-6", `{"type":"adaptive","display":"summarized"}`, bot,
			`{"type":"adaptive","display":"summarized","block_binding":{"prefix_mismatch_behavior":"drop_block"}}`},
		{"sonnet, a null binding is none", "claude-sonnet-5-6", `{"type":"adaptive","block_binding":null}`, bot, dropped},
		{"opus, the caller's own", "claude-opus-5-6",
			`{"type":"adaptive","block_binding":{"prefix_mismatch_behavior":"error"}}`, bot,
			`{"type":"adaptive","block_binding":{"prefix_mismatch_behavior":"error"}}`},
		{"sonnet, the caller's own", "claude-sonnet-5-6",
			`{"type":"adaptive","block_binding":{"prefix_mismatch_behavior":"error"}}`, bot,
			`{"type":"adaptive","block_binding":{"prefix_mismatch_behavior":"error"}}`},
		{"disabled becomes adaptive, and so takes the binding", "claude-opus-5-6", `{"type":"disabled"}`, bot,
			`{"type":"adaptive","display":"omitted","block_binding":{"prefix_mismatch_behavior":"drop_block"}}`},
		{"a budget", "claude-opus-5-6", `{"type":"enabled","budget_tokens":2048}`, bot,
			`{"type":"enabled","budget_tokens":2048}`},
		{"opus 5.5", "claude-opus-5-5", `{"type":"adaptive"}`, bot, `{"type":"adaptive"}`},
		{"a count of tokens", "claude-opus-5-6", `{"type":"adaptive"}`,
			claude.PassOptions{Token: "tok", CountTokens: true}, `{"type":"adaptive"}`},
		{"Claude Code", "claude-opus-5-6", `{"type":"adaptive"}`, claude.PassOptions{Token: "tok"}, `{"type":"adaptive"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			raw := `{"model":"m","max_tokens":64,"messages":[{"role":"user","content":"go"}]`
			if tc.thinking != "" {
				raw += `,"thinking":` + tc.thinking
			}

			opt := tc.opt
			opt.Model = tc.model

			passed, err := claude.PassThrough([]byte(raw+`}`), opt)
			require.NoError(t, err)

			var body struct {
				Thinking json.RawMessage `json:"thinking"`
			}
			require.NoError(t, json.Unmarshal(passed.Body, &body))
			require.JSONEq(t, tc.want, string(body.Thinking))

			if tc.want == dropped {
				assert.Contains(t, passed.Wire.Headers["Anthropic-Beta"], bindingBeta)
			}
		})
	}
}
