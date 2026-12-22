package googleinteractions

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func asMap(t *testing.T, v any) map[string]any {
	t.Helper()

	m, ok := v.(map[string]any)
	require.True(t, ok, "expected map[string]any, got %T", v)

	return m
}

func asSlice(t *testing.T, v any) []any {
	t.Helper()

	s, ok := v.([]any)
	require.True(t, ok, "expected []any, got %T", v)

	return s
}

func TestBuildRequest_BasicAndGenerationConfig(t *testing.T) {
	t.Parallel()

	chat := `{
		"messages": [
			{"role": "system", "content": "You are helpful."},
			{"role": "developer", "content": "Be concise."},
			{"role": "user", "content": "Hello!"}
		],
		"reasoning_effort": "xhigh",
		"max_completion_tokens": 90000,
		"temperature": 0.4,
		"top_p": 0.9,
		"seed": 42,
		"stop": ["END", "STOP"]
	}`

	req, err := BuildRequest([]byte(chat), Options{Model: "gemini-4-hydrogen"})
	require.NoError(t, err)

	var body map[string]any
	require.NoError(t, json.Unmarshal(req.Body, &body))

	assert.Equal(t, "gemini-4-hydrogen", body["model"])
	assert.Equal(t, false, body["store"])
	assert.Equal(t, true, body["stream"])
	assert.Equal(t, "You are helpful.\n\nBe concise.", body["system_instruction"])

	genCfg := asMap(t, body["generation_config"])
	assert.Equal(t, "xhigh", genCfg["thinking_level"])
	assert.Equal(t, "auto", genCfg["thinking_summaries"])
	assert.InDelta(t, float64(MaxOutputTokens), genCfg["max_output_tokens"], 1e-9)
	assert.InDelta(t, 0.4, genCfg["temperature"], 1e-9)
	assert.InDelta(t, 0.9, genCfg["top_p"], 1e-9)
	assert.InDelta(t, float64(42), genCfg["seed"], 1e-9)
	assert.Equal(t, []any{"END", "STOP"}, genCfg["stop_sequences"])

	input := asSlice(t, body["input"])
	require.Len(t, input, 1)

	step := asMap(t, input[0])
	assert.Equal(t, "user_input", step["type"])
	content := asSlice(t, step["content"])
	require.Len(t, content, 1)
	assert.Equal(t, map[string]any{"type": "text", "text": "Hello!"}, content[0])
}

func TestBuildRequest_ValidationErrors(t *testing.T) {
	t.Parallel()

	_, err := BuildRequest([]byte(`{invalid`), Options{Model: "gemini-4-neon"})
	require.Error(t, err)

	_, err = BuildRequest([]byte(`{"messages":[]}`), Options{Model: ""})
	require.Error(t, err)
}

func TestNormalizeThinkingLevel(t *testing.T) {
	t.Parallel()

	cases := []struct {
		model  string
		effort string
		want   string
	}{
		{"gemini-4-hydrogen", "minimal", "low"},
		{"gemini-4-hydrogen", "low", "low"},
		{"gemini-4-hydrogen", "xhigh", "xhigh"},
		{"gemini-4-hydrogen", "max", "xhigh"},
		{"gemini-4-neon", "xhigh", "xhigh"},
		{"gemini-4-carbon", "minimal", "low"},
		{"gemini-4-carbon", "medium", "medium"},
		{"gemini-4-carbon", "xhigh", "high"},
		{"gemini-3.5-flash-lite", "minimal", "minimal"},
		{"gemini-3.5-flash-lite", "xhigh", "high"},
		{"gemini-flash-lite-latest", "max", "high"},
		{"gemini-4-hydrogen", "", ""},
		{"gemini-4-hydrogen", "unknown", ""},
	}

	for _, tc := range cases {
		assert.Equal(t, tc.want, NormalizeThinkingLevel(tc.model, tc.effort),
			"model=%s effort=%s", tc.model, tc.effort)
	}
}

func TestBuildRequest_HideThinkingSummaryAndNestedReasoning(t *testing.T) {
	t.Parallel()

	chat := `{
		"messages": [{"role": "user", "content": "Hi"}],
		"reasoning": {"effort": "high"}
	}`

	req, err := BuildRequest([]byte(chat), Options{
		Model:               "gemini-4-carbon",
		HideThinkingSummary: true,
	})
	require.NoError(t, err)

	var body map[string]any
	require.NoError(t, json.Unmarshal(req.Body, &body))

	genCfg := asMap(t, body["generation_config"])
	assert.Equal(t, "high", genCfg["thinking_level"])
	_, hasSummary := genCfg["thinking_summaries"]
	assert.False(t, hasSummary)
}

func TestBuildRequest_ToolsSchemaAndToolChoice(t *testing.T) {
	t.Parallel()

	chat := `{
		"messages": [{"role": "user", "content": "Check weather"}],
		"tools": [{
			"type": "function",
			"function": {
				"name": "mcp.weather/get",
				"description": "Get weather",
				"parameters": {
					"$schema": "https://json-schema.org/draft/2020-12/schema",
					"type": "object",
					"additionalProperties": false,
					"properties": {
						"city": {
							"anyOf": [{"type": "null"}, {"type": "string", "minLength": "2"}],
							"x-custom": true
						},
						"unit": {
							"enum": ["C", "F"]
						}
					},
					"required": ["city", "nonexistent"]
				}
			}
		}],
		"tool_choice": {"type": "function", "function": {"name": "mcp.weather/get"}}
	}`

	req, err := BuildRequest([]byte(chat), Options{Model: "gemini-4-neon"})
	require.NoError(t, err)

	assert.Equal(t, "mcp.weather/get", req.Names.Original("mcp_weather_get"))

	var body map[string]any
	require.NoError(t, json.Unmarshal(req.Body, &body))

	tools := asSlice(t, body["tools"])
	require.Len(t, tools, 1)
	tool := asMap(t, tools[0])
	assert.Equal(t, "function", tool["type"])
	assert.Equal(t, "mcp_weather_get", tool["name"])
	assert.Equal(t, "Get weather", tool["description"])

	params := asMap(t, tool["parameters"])
	_, hasSchema := params["$schema"]
	assert.False(t, hasSchema)
	_, hasAdditional := params["additionalProperties"]
	assert.False(t, hasAdditional)
	assert.Equal(t, []any{"city"}, params["required"])

	props := asMap(t, params["properties"])
	city := asMap(t, props["city"])
	assert.Equal(t, "string", city["type"])
	assert.InDelta(t, float64(2), city["minLength"], 1e-9)
	_, hasCustom := city["x-custom"]
	assert.False(t, hasCustom)

	genCfg := asMap(t, body["generation_config"])
	assert.Equal(t, map[string]any{
		"allowed_tools": map[string]any{
			"mode":  "any",
			"tools": []any{"mcp_weather_get"},
		},
	}, genCfg["tool_choice"])
}

func TestBuildRequest_ImagesInUserAndToolResult(t *testing.T) {
	t.Parallel()

	chat := `{
		"messages": [
			{
				"role": "user",
				"content": [
					{"type": "text", "text": "Inspect this"},
					{"type": "image_url", "image_url": {"url": "data:image/png;base64,iVBORw0KGgo="}}
				]
			},
			{
				"role": "assistant",
				"tool_calls": [
					{"id": "call_1", "type": "function", "function": {"name": "screenshot", "arguments": "{}"}}
				]
			},
			{
				"role": "tool",
				"tool_call_id": "call_1",
				"content": [
					{"type": "text", "text": "Captured"},
					{"type": "image_url", "image_url": {"url": "data:image/jpeg;base64,/9j/4AAQ"}}
				]
			}
		]
	}`

	req, err := BuildRequest([]byte(chat), Options{Model: "gemini-4-hydrogen"})
	require.NoError(t, err)

	var body map[string]any
	require.NoError(t, json.Unmarshal(req.Body, &body))

	steps := asSlice(t, body["input"])
	require.Len(t, steps, 3)

	userStep := asMap(t, steps[0])
	assert.Equal(t, "user_input", userStep["type"])
	assert.Equal(t, []any{
		map[string]any{"type": "text", "text": "Inspect this"},
		map[string]any{"type": "image", "mime_type": "image/png", "data": "iVBORw0KGgo="},
	}, userStep["content"])

	toolStep := asMap(t, steps[2])
	assert.Equal(t, "function_result", toolStep["type"])
	assert.Equal(t, "call_1", toolStep["call_id"])
	assert.Equal(t, "screenshot", toolStep["name"])
	assert.Equal(t, false, toolStep["is_error"])
	assert.Equal(t, []any{
		map[string]any{"type": "text", "text": "Captured"},
		map[string]any{"type": "image", "mime_type": "image/jpeg", "data": "/9j/4AAQ"},
	}, toolStep["result"])
}

func TestBuildRequest_ThoughtSignatureReplayAndSentinelFallback(t *testing.T) {
	t.Parallel()

	// Valid base64 signatures (length multiple of 4).
	validThoughtSig := "YWJjZGVmZ2g="
	validCallSig := "MTIzNDU2Nzg="

	chat := `{
		"messages": [
			{"role": "user", "content": "Step 1"},
			{
				"role": "assistant",
				"reasoning_content": "Thinking about tool 1",
				"thought_signature": "` + validThoughtSig + `",
				"tool_calls": [
					{"id": "call_1", "type": "function", "function": {"name": "read_file", "arguments": "{\"path\":\"a.go\"}"}}
				]
			},
			{"role": "tool", "tool_call_id": "call_1", "content": "file contents"},
			{
				"role": "assistant",
				"tool_calls": [
					{"id": "call_2", "type": "function", "function": {"name": "edit_file", "arguments": "{\"path\":\"a.go\"}"}}
				]
			},
			{"role": "tool", "tool_call_id": "call_2", "content": "ok"},
			{
				"role": "assistant",
				"reasoning_content": "Unsigned thought from another model",
				"thought_signature": "not-valid-base64!",
				"tool_calls": [
					{"id": "call_3", "type": "function", "function": {"name": "run_tests", "arguments": ""}},
					{"id": "call_4", "type": "function", "function": {"name": "lint", "arguments": "{}"}}
				]
			},
			{"role": "tool", "tool_call_id": "call_3", "content": "failed", "is_error": true},
			{"role": "tool", "tool_call_id": "call_4", "content": "clean"}
		]
	}`

	req, err := BuildRequest([]byte(chat), Options{
		Model: "gemini-4-neon",
		Signatures: func(model, callID string) string {
			if model == "gemini-4-neon" && callID == "call_2" {
				return validCallSig
			}

			return ""
		},
	})
	require.NoError(t, err)

	var body map[string]any
	require.NoError(t, json.Unmarshal(req.Body, &body))

	steps := asSlice(t, body["input"])
	require.Len(t, steps, 10)

	// Turn 1: signed thought replays verbatim; call_1 in same turn needs no signature.
	thoughtStep := asMap(t, steps[1])
	assert.Equal(t, "thought", thoughtStep["type"])
	assert.Equal(t, validThoughtSig, thoughtStep["signature"])
	assert.Equal(t, []any{map[string]any{"type": "text", "text": "Thinking about tool 1"}}, thoughtStep["summary"])

	call1 := asMap(t, steps[2])
	assert.Equal(t, "function_call", call1["type"])
	assert.Equal(t, "call_1", call1["id"])
	_, hasSig1 := call1["signature"]
	assert.False(t, hasSig1)

	// Turn 2: call_2 gets cached signature from Options.Signatures.
	call2 := asMap(t, steps[4])
	assert.Equal(t, "function_call", call2["type"])
	assert.Equal(t, "call_2", call2["id"])
	assert.Equal(t, validCallSig, call2["signature"])

	// Turn 3: invalid thought_signature is dropped; call_3 gets SkipSignature sentinel, call_4 omits it.
	call3 := asMap(t, steps[6])
	assert.Equal(t, "function_call", call3["type"])
	assert.Equal(t, "call_3", call3["id"])
	assert.Equal(t, SkipSignature, call3["signature"])

	call4 := asMap(t, steps[7])
	assert.Equal(t, "function_call", call4["type"])
	assert.Equal(t, "call_4", call4["id"])
	_, hasSig4 := call4["signature"]
	assert.False(t, hasSig4)

	res3 := asMap(t, steps[8])
	assert.Equal(t, "function_result", res3["type"])
	assert.Equal(t, true, res3["is_error"])
	assert.Equal(t, "failed", res3["result"])
}

func TestStream_ThinkingTextToolCallsUsageAndCompletion(t *testing.T) {
	t.Parallel()

	kept := map[string]string{}
	stream := NewStream("chatcmpl-1", 1700000000, "gemini-4-hydrogen", Names{"mcp_read": "mcp.read"})
	stream.KeepSignatures(func(model, callID, signature string) {
		kept[model+":"+callID] = signature
	})

	events := []string{
		`{"event_type":"interaction.created","interaction":{"id":"int_abc"}}`,
		`{"event_type":"step.start","index":0,"step":{"type":"thought"}}`,
		`{"event_type":"step.delta","index":0,"delta":` +
			`{"type":"thought_summary","content":{"type":"text","text":"Let me check."}}}`,
		`{"event_type":"step.delta","index":0,"delta":{"type":"thought_signature","signature":"YWJj"}}`,
		`{"event_type":"step.delta","index":0,"delta":{"type":"thought_signature","signature":"ZGVm"}}`,
		`{"event_type":"step.stop","index":0}`,
		`{"event_type":"step.start","index":1,"step":{"type":"model_output"}}`,
		`{"event_type":"step.delta","index":1,"delta":{"type":"text","text":"Reading file..."}}`,
		`{"event_type":"step.stop","index":1}`,
		`{"event_type":"step.start","index":2,"step":{"type":"function_call","id":"fc_1","name":"mcp_read"}}`,
		`{"event_type":"step.delta","index":2,"delta":{"type":"arguments_delta","arguments":"{\"path\":"}}`,
		`{"event_type":"step.delta","index":2,"delta":{"type":"arguments_delta","arguments":"\"main.go\"}"}}`,
		`{"event_type":"step.stop","index":2}`,
		`{"event_type":"interaction.completed","interaction":{"id":"int_abc","status":"requires_action",` +
			`"usage":{"total_input_tokens":1000,"total_cached_tokens":600,"total_output_tokens":120,` +
			`"total_thought_tokens":80,"total_tokens":1200}}}`,
		`[DONE]`,
	}

	var chunks []map[string]any

	for _, raw := range events {
		for _, out := range stream.Event([]byte(raw)) {
			var c map[string]any
			require.NoError(t, json.Unmarshal(out, &c))
			chunks = append(chunks, c)
		}
	}

	assert.True(t, stream.Finished())
	assert.Nil(t, stream.Failed())
	assert.Equal(t, "int_abc", stream.InteractionID())
	assert.Equal(t, map[string]string{"gemini-4-hydrogen:fc_1": "YWJjZGVm"}, kept)

	// Expect chunks: reasoning, reasoning_details, text, tool start, args delta 1, args delta 2, finish, usage.
	require.Len(t, chunks, 8)

	// First chunk sets role: assistant and reasoning_content.
	firstDelta := asMap(t, asMap(t, asSlice(t, chunks[0]["choices"])[0])["delta"])
	assert.Equal(t, "assistant", firstDelta["role"])
	assert.Equal(t, "Let me check.", firstDelta["reasoning_content"])

	// Second chunk emits reasoning_details on step.stop with the accumulated signature.
	detailsDelta := asMap(t, asMap(t, asSlice(t, chunks[1]["choices"])[0])["delta"])
	assert.Equal(t, []any{map[string]any{
		"type":      "reasoning.text",
		"text":      "Let me check.",
		"signature": "YWJjZGVm",
		"format":    ReasoningDetailFormat,
		"model":     "gemini-4-hydrogen",
		"index":     float64(0),
	}}, detailsDelta["reasoning_details"])

	// Third chunk has content without repeating role.
	thirdDelta := asMap(t, asMap(t, asSlice(t, chunks[2]["choices"])[0])["delta"])
	_, hasRole := thirdDelta["role"]
	assert.False(t, hasRole)
	assert.Equal(t, "Reading file...", thirdDelta["content"])

	// Fourth chunk opens tool call with original un-sanitized name.
	toolStartDelta := asMap(t, asMap(t, asSlice(t, chunks[3]["choices"])[0])["delta"])
	tc0 := asMap(t, asSlice(t, toolStartDelta["tool_calls"])[0])
	assert.Equal(t, "fc_1", tc0["id"])
	assert.Equal(t, "mcp.read", asMap(t, tc0["function"])["name"])

	// Finish chunk has finish_reason: tool_calls.
	finishChoice := asMap(t, asSlice(t, chunks[6]["choices"])[0])
	assert.Equal(t, "tool_calls", finishChoice["finish_reason"])

	// Final usage chunk.
	usageChunk := chunks[7]
	assert.Empty(t, usageChunk["choices"])
	usage := asMap(t, usageChunk["usage"])
	assert.InDelta(t, float64(1000), usage["prompt_tokens"], 1e-9)
	assert.InDelta(t, float64(200), usage["completion_tokens"], 1e-9) // 120 output + 80 thought
	assert.InDelta(t, float64(1200), usage["total_tokens"], 1e-9)
	assert.InDelta(t, float64(600), asMap(t, usage["prompt_tokens_details"])["cached_tokens"], 1e-9)
	assert.InDelta(t, float64(80), asMap(t, usage["completion_tokens_details"])["reasoning_tokens"], 1e-9)

	// Non-streaming completion JSON.
	var completion map[string]any
	require.NoError(t, json.Unmarshal(stream.Completion(), &completion))
	assert.Equal(t, "chat.completion", completion["object"])
	choice := asMap(t, asSlice(t, completion["choices"])[0])
	assert.Equal(t, "tool_calls", choice["finish_reason"])
	msg := asMap(t, choice["message"])
	assert.Equal(t, "Reading file...", msg["content"])
	assert.Equal(t, "Let me check.", msg["reasoning_content"])
	assert.Equal(t, []any{map[string]any{
		"type":      "reasoning.text",
		"text":      "Let me check.",
		"signature": "YWJjZGVm",
		"format":    ReasoningDetailFormat,
		"model":     "gemini-4-hydrogen",
		"index":     float64(0),
	}}, msg["reasoning_details"])
	toolCalls := asSlice(t, msg["tool_calls"])
	require.Len(t, toolCalls, 1)
	fn := asMap(t, asMap(t, toolCalls[0])["function"])
	assert.Equal(t, "mcp.read", fn["name"])
	fnArgs, ok := fn["arguments"].(string)
	require.True(t, ok)
	assert.JSONEq(t, `{"path":"main.go"}`, fnArgs)
}

func TestTwoTurnReplay_RecordedPayloads(t *testing.T) {
	t.Parallel()

	// Recorded Interactions SSE payloads from omp (can1357/oh-my-pi @ 925afcc839,
	// packages/ai/test/google-interactions.test.ts:13-14,45-99), captured from the
	// live per-user quota endpoint with truncated valid-base64 signatures.
	const (
		sigCall    = "Et4CCtsCAWkUfROH5SxXBgsP"
		sigSummary = "Es8KCswKAWkUfRNkTU24eSaE"
	)

	toolCallTurn := []string{
		`{"interaction":{"id":"","status":"in_progress","object":"interaction","model":"gemini-4-hydrogen"},"event_type":"interaction.created"}`,
		`{"interaction_id":"","status":"in_progress","event_type":"interaction.status_update"}`,
		`{"index":0,"step":{"type":"thought"},"event_type":"step.start"}`,
		`{"index":0,"delta":{"signature":"` + sigCall + `","type":"thought_signature"},"event_type":"step.delta"}`,
		`{"index":0,"event_type":"step.stop"}`,
		`{"index":1,"step":{"id":"call_14541487277061560791","type":"function_call","name":"read_file","arguments":{}},"event_type":"step.start"}`,
		`{"index":1,"delta":{"arguments":"{\"path\":\"src/auth.py\"}","type":"arguments_delta"},"event_type":"step.delta"}`,
		`{"index":1,"event_type":"step.stop"}`,
		`{"interaction":{"id":"","status":"requires_action","usage":{"total_tokens":184,"total_input_tokens":110,"total_cached_tokens":0,"total_output_tokens":26,"total_thought_tokens":48},"object":"interaction"},"event_type":"interaction.completed"}`,
		`[DONE]`,
	}

	summaryTurn := []string{
		`{"interaction":{"id":"","status":"in_progress","object":"interaction","model":"gemini-4-hydrogen"},"event_type":"interaction.created"}`,
		`{"index":0,"step":{"type":"thought"},"event_type":"step.start"}`,
		`{"index":0,"delta":{"content":{"text":"**Listing Prime Numbers**\n\n","type":"text"},"type":"thought_summary"},"event_type":"step.delta"}`,
		`{"index":0,"delta":{"signature":"` + sigSummary + `","type":"thought_signature"},"event_type":"step.delta"}`,
		`{"index":0,"event_type":"step.stop"}`,
		`{"index":1,"step":{"type":"model_output"},"event_type":"step.start"}`,
		`{"index":1,"delta":{"text":"17","type":"text"},"event_type":"step.delta"}`,
		`{"index":1,"event_type":"step.stop"}`,
		`{"interaction":{"id":"","status":"completed","usage":{"total_tokens":602,"total_input_tokens":50,"total_cached_tokens":20,"total_output_tokens":6,"total_thought_tokens":546},"object":"interaction"},"event_type":"interaction.completed"}`,
		`[DONE]`,
	}

	runTurn1 := func(
		t *testing.T, clientModel, upstreamModel string, frames []string,
	) (assistantMsg map[string]any, kept map[string]string, streamedDetails []any) {
		t.Helper()

		kept = map[string]string{}
		stream := NewStream("chatcmpl-replay", 1700000000, clientModel, nil)
		if upstreamModel != "" {
			stream.WithUpstreamModel(upstreamModel)
		}

		stream.KeepSignatures(func(model, callID, signature string) {
			kept[model+":"+callID] = signature
		})

		for _, frame := range frames {
			for _, rawChunk := range stream.Event([]byte(frame)) {
				var chunk map[string]any
				require.NoError(t, json.Unmarshal(rawChunk, &chunk))

				choices := asSlice(t, chunk["choices"])
				if len(choices) == 0 {
					continue
				}

				delta := asMap(t, asMap(t, choices[0])["delta"])
				if details, ok := delta["reasoning_details"]; ok {
					streamedDetails = append(streamedDetails, asSlice(t, details)...)
				}
			}
		}

		require.True(t, stream.Finished())
		require.Nil(t, stream.Failed())

		var completion map[string]any
		require.NoError(t, json.Unmarshal(stream.Completion(), &completion))

		choice := asMap(t, asSlice(t, completion["choices"])[0])

		return asMap(t, choice["message"]), kept, streamedDetails
	}

	t.Run("tool call turn replays user_input thought(signed) function_call function_result", func(t *testing.T) {
		t.Parallel()

		assistantMsg, kept, streamedDetails := runTurn1(t,
			"google-ai-ultra-subscription/gemini-4-hydrogen", "gemini-4-hydrogen", toolCallTurn)
		assert.Len(t, streamedDetails, 1, "SSE stream must emit reasoning_details for signed thought")

		turn2Chat, err := json.Marshal(map[string]any{
			"messages": []any{
				map[string]any{"role": "user", "content": "What is in src/auth.py?"},
				assistantMsg,
				map[string]any{
					"role":         "tool",
					"tool_call_id": "call_14541487277061560791",
					"name":         "read_file",
					"content":      "ok",
				},
			},
		})
		require.NoError(t, err)

		req, err := BuildRequest(turn2Chat, Options{
			Model: "gemini-4-hydrogen",
			Signatures: func(model, callID string) string {
				return kept[model+":"+callID]
			},
		})
		require.NoError(t, err)

		var body map[string]any
		require.NoError(t, json.Unmarshal(req.Body, &body))

		steps := asSlice(t, body["input"])
		require.Len(t, steps, 4)

		assert.Equal(t, map[string]any{
			"type":    "user_input",
			"content": []any{map[string]any{"type": "text", "text": "What is in src/auth.py?"}},
		}, steps[0])
		assert.Equal(t, map[string]any{
			"type":      "thought",
			"signature": sigCall,
		}, steps[1])
		assert.Equal(t, map[string]any{
			"type":      "function_call",
			"id":        "call_14541487277061560791",
			"name":      "read_file",
			"arguments": map[string]any{"path": "src/auth.py"},
		}, steps[2])
		assert.Equal(t, map[string]any{
			"type":     "function_result",
			"call_id":  "call_14541487277061560791",
			"name":     "read_file",
			"result":   "ok",
			"is_error": false,
		}, steps[3])
	})

	t.Run("text-only turn replays user_input thought(signed, summary) model_output user_input", func(t *testing.T) {
		t.Parallel()

		assistantMsg, _, streamedDetails := runTurn1(t,
			"google-ai-ultra-subscription/gemini-4-hydrogen", "gemini-4-hydrogen", summaryTurn)
		assert.Len(t, streamedDetails, 1, "SSE stream must emit reasoning_details for signed thought")

		turn2Chat, err := json.Marshal(map[string]any{
			"messages": []any{
				map[string]any{"role": "user", "content": "What is the 7th prime?"},
				assistantMsg,
				map[string]any{"role": "user", "content": "And the 8th?"},
			},
		})
		require.NoError(t, err)

		req, err := BuildRequest(turn2Chat, Options{Model: "gemini-4-hydrogen"})
		require.NoError(t, err)

		var body map[string]any
		require.NoError(t, json.Unmarshal(req.Body, &body))

		steps := asSlice(t, body["input"])
		require.Len(t, steps, 4)

		assert.Equal(t, "user_input", asMap(t, steps[0])["type"])
		assert.Equal(t, map[string]any{
			"type":      "thought",
			"signature": sigSummary,
			"summary":   []any{map[string]any{"type": "text", "text": "**Listing Prime Numbers**\n\n"}},
		}, steps[1])
		assert.Equal(t, map[string]any{
			"type":    "model_output",
			"content": []any{map[string]any{"type": "text", "text": "17"}},
		}, steps[2])
		assert.Equal(t, "user_input", asMap(t, steps[3])["type"])
	})

	t.Run("signature from another model is not replayed", func(t *testing.T) {
		t.Parallel()

		assistantMsg, kept, _ := runTurn1(t,
			"google-ai-ultra-subscription/gemini-4-hydrogen", "gemini-4-hydrogen", toolCallTurn)

		turn2Chat, err := json.Marshal(map[string]any{
			"messages": []any{
				map[string]any{"role": "user", "content": "What is in src/auth.py?"},
				assistantMsg,
				map[string]any{
					"role":         "tool",
					"tool_call_id": "call_14541487277061560791",
					"name":         "read_file",
					"content":      "ok",
				},
			},
		})
		require.NoError(t, err)

		req, err := BuildRequest(turn2Chat, Options{
			Model: "gemini-4-carbon",
			Signatures: func(model, callID string) string {
				return kept[model+":"+callID]
			},
		})
		require.NoError(t, err)

		var body map[string]any
		require.NoError(t, json.Unmarshal(req.Body, &body))

		steps := asSlice(t, body["input"])
		require.Len(t, steps, 3)
		assert.Equal(t, "user_input", asMap(t, steps[0])["type"])
		assert.Equal(t, map[string]any{
			"type":      "function_call",
			"id":        "call_14541487277061560791",
			"name":      "read_file",
			"arguments": map[string]any{"path": "src/auth.py"},
			"signature": SkipSignature,
		}, steps[1])
		assert.Equal(t, "function_result", asMap(t, steps[2])["type"])
	})

	t.Run("unsigned thought is not sent as signed", func(t *testing.T) {
		t.Parallel()

		unsignedTurn := []string{
			`{"interaction":{"id":"","status":"in_progress","object":"interaction","model":"gemini-4-hydrogen"},"event_type":"interaction.created"}`,
			`{"index":0,"step":{"type":"thought"},"event_type":"step.start"}`,
			`{"index":0,"delta":{"content":{"text":"Thinking without signature","type":"text"},"type":"thought_summary"},"event_type":"step.delta"}`,
			`{"index":0,"event_type":"step.stop"}`,
			`{"index":1,"step":{"id":"call_unsigned","type":"function_call","name":"read_file","arguments":{}},"event_type":"step.start"}`,
			`{"index":1,"delta":{"arguments":"{\"path\":\"a.go\"}","type":"arguments_delta"},"event_type":"step.delta"}`,
			`{"index":1,"event_type":"step.stop"}`,
			`{"interaction":{"id":"","status":"requires_action","object":"interaction"},"event_type":"interaction.completed"}`,
			`[DONE]`,
		}

		assistantMsg, _, streamedDetails := runTurn1(t, "gemini-4-hydrogen", "", unsignedTurn)
		assert.Empty(t, streamedDetails)

		turn2Chat, err := json.Marshal(map[string]any{
			"messages": []any{
				map[string]any{"role": "user", "content": "Read a.go"},
				assistantMsg,
				map[string]any{
					"role":         "tool",
					"tool_call_id": "call_unsigned",
					"name":         "read_file",
					"content":      "ok",
				},
			},
		})
		require.NoError(t, err)

		req, err := BuildRequest(turn2Chat, Options{Model: "gemini-4-hydrogen"})
		require.NoError(t, err)

		var body map[string]any
		require.NoError(t, json.Unmarshal(req.Body, &body))

		steps := asSlice(t, body["input"])
		require.Len(t, steps, 3)
		assert.Equal(t, "user_input", asMap(t, steps[0])["type"])
		assert.Equal(t, map[string]any{
			"type":      "function_call",
			"id":        "call_unsigned",
			"name":      "read_file",
			"arguments": map[string]any{"path": "a.go"},
			"signature": SkipSignature,
		}, steps[1])
		assert.Equal(t, "function_result", asMap(t, steps[2])["type"])
	})
}

func TestStream_IncompleteAndErrors(t *testing.T) {
	t.Parallel()

	t.Run("incomplete maps to length", func(t *testing.T) {
		t.Parallel()

		s := NewStream("id-1", 100, "gemini-4-carbon", nil)
		s.Event([]byte(`{"event_type":"step.delta","index":0,"delta":{"type":"text","text":"partial"}}`))
		chunks := s.Event([]byte(`{"event_type":"interaction.completed","interaction":{"status":"incomplete"}}`))
		require.Len(t, chunks, 1)
		assert.True(t, s.Finished())

		var comp map[string]any
		require.NoError(t, json.Unmarshal(s.Completion(), &comp))
		choice := asMap(t, asSlice(t, comp["choices"])[0])
		assert.Equal(t, "length", choice["finish_reason"])
		assert.Equal(t, "partial", asMap(t, choice["message"])["content"])
	})

	t.Run("sse error frame sets failure", func(t *testing.T) {
		t.Parallel()

		s := NewStream("id-2", 100, "gemini-4-carbon", nil)
		s.Event([]byte(`{"event_type":"error","error":{"code":503,"message":"backend overloaded"}}`))
		assert.False(t, s.Finished())
		require.NotNil(t, s.Failed())
		assert.Equal(t, 503, s.Failed().Status)
		assert.Equal(t, "backend overloaded", s.Failed().Message)
	})

	t.Run("interaction failed status sets failure", func(t *testing.T) {
		t.Parallel()

		s := NewStream("id-3", 100, "gemini-4-carbon", nil)
		ev := `{"event_type":"interaction.completed","interaction":` +
			`{"status":"failed","errors":[{"code":"CONTENT_BLOCKED","message":"blocked by policy"}]}}`
		s.Event([]byte(ev))
		assert.False(t, s.Finished())
		require.NotNil(t, s.Failed())
		assert.Equal(t, "CONTENT_BLOCKED", s.Failed().Code)
		assert.Equal(t, "blocked by policy", s.Failed().Message)
	})
}

func TestClassifyError_429ThreeWay(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	t.Run("unavailable zero quotaValue", func(t *testing.T) {
		t.Parallel()

		body := `{
			"error": {
				"code": 429,
				"message": "Resource has been exhausted",
				"details": [{
					"@type": "type.googleapis.com/google.rpc.QuotaFailure",
					"violations": [{"quotaId": "GenerateContentPerMinute", "quotaValue": "0"}]
				}]
			}
		}`
		f := ClassifyError(429, nil, []byte(body), "gemini-4-hydrogen")
		assert.Equal(t, ClassQuotaUnavailable, f.Class)
		assert.False(t, f.Retryable)
		assert.False(t, f.CoolAccount)
		assert.Zero(t, f.RetryAfter)
	})

	t.Run("unavailable sanitized limit 0", func(t *testing.T) {
		t.Parallel()

		body := `{"error":{"code":429,"message":"Rate limit exceeded for model gemini-x (limit: 0 tokens per month)"}}`
		f := ClassifyError(429, nil, []byte(body), "gemini-x")
		assert.Equal(t, ClassQuotaUnavailable, f.Class)
		assert.False(t, f.Retryable)
		assert.False(t, f.CoolAccount)
	})

	t.Run("unavailable upgrade tier without retry", func(t *testing.T) {
		t.Parallel()

		body := `{"error":{"code":429,"message":"Quota exceeded. Please upgrade your tier to access this model."}}`
		f := ClassifyError(429, nil, []byte(body), "gemini-x")
		assert.Equal(t, ClassQuotaUnavailable, f.Class)
		assert.False(t, f.Retryable)
		assert.False(t, f.CoolAccount)
	})

	t.Run("allowance monthly text ignores short retry-after", func(t *testing.T) {
		t.Parallel()

		headers := http.Header{"Retry-After": []string{"30"}}
		body := `{"error":{"code":429,` +
			`"message":"You've reached your monthly Google AI Ultra allowance in third-party apps."}}`
		f := ClassifyError(429, headers, []byte(body), "gemini-4-hydrogen")
		assert.Equal(t, ClassQuotaAllowance, f.Class)
		assert.False(t, f.Retryable)
		assert.True(t, f.CoolAccount)
		assert.Zero(t, f.RetryAfter)
	})

	t.Run("allowance RetryInfo >= 300s keeps countdown", func(t *testing.T) {
		t.Parallel()

		body := `{
			"error": {
				"code": 429,
				"message": "Quota exceeded",
				"details": [
					{
						"@type": "type.googleapis.com/google.rpc.QuotaFailure",
						"violations": [{"quotaId": "TokensPer30Days", "quotaValue": "1000000"}]
					},
					{"@type": "type.googleapis.com/google.rpc.RetryInfo", "retryDelay": "19104s"}
				]
			}
		}`
		f := ClassifyError(429, nil, []byte(body), "gemini-4-hydrogen")
		assert.Equal(t, ClassQuotaAllowance, f.Class)
		assert.False(t, f.Retryable)
		assert.True(t, f.CoolAccount)
		assert.Equal(t, 19104*time.Second, f.RetryAfter)
	})

	t.Run("allowance parsed from message duration >= 300s", func(t *testing.T) {
		t.Parallel()

		body := `{"error":{"code":429,"message":"Quota exceeded. Please retry in 5h18m24s."}}`
		f := ClassifyError(429, nil, []byte(body), "gemini-4-hydrogen")
		assert.Equal(t, ClassQuotaAllowance, f.Class)
		assert.True(t, f.CoolAccount)
		assert.Equal(t, 5*time.Hour+18*time.Minute+24*time.Second, f.RetryAfter)
	})

	// A wait of MinResetCountdown or more reads as the allowance countdown only when Google does not say the model
	// is out of capacity (issue #2863).
	for _, tc := range []struct {
		name    string
		headers http.Header
		body    string
	}{
		{
			name: "capacity reason with 300s RetryInfo",
			body: `{"error":{"code":429,"message":"No capacity available","details":[` +
				`{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"MODEL_CAPACITY_EXHAUSTED"},` +
				`{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"300s"}]}}`,
		},
		{
			name:    "high demand with 300s Retry-After",
			headers: http.Header{"Retry-After": []string{"300"}},
			body:    `{"error":{"code":429,"message":"gemini-4-hydrogen is currently experiencing high demand"}}`,
		},
	} {
		t.Run(tc.name+" is model overload", func(t *testing.T) {
			t.Parallel()

			f := ClassifyError(429, tc.headers, []byte(tc.body), "gemini-4-hydrogen")
			assert.Equal(t, ClassModelOverloaded, f.Class)
			assert.False(t, f.CoolAccount)
			assert.Equal(t, 300*time.Second, f.RetryAfter)
		})
	}

	t.Run("burst with Retry-After header", func(t *testing.T) {
		t.Parallel()

		headers := http.Header{"Retry-After": []string{"22"}}
		body := `{"error":{"code":429,"message":"Too many requests per minute"}}`
		f := ClassifyError(429, headers, []byte(body), "gemini-4-neon")
		assert.Equal(t, ClassQuotaBurst, f.Class)
		assert.True(t, f.Retryable)
		assert.False(t, f.CoolAccount)
		assert.Equal(t, 22*time.Second, f.RetryAfter)
	})

	t.Run("burst without Retry-After uses 15s default", func(t *testing.T) {
		t.Parallel()

		body := `{"error":{"code":429,"message":"Rate limited"}}`
		f := ClassifyError(429, nil, []byte(body), "gemini-4-neon")
		assert.Equal(t, ClassQuotaBurst, f.Class)
		assert.True(t, f.Retryable)
		assert.False(t, f.CoolAccount)
		assert.Equal(t, DefaultBurstRetryAfter, f.RetryAfter)
	})

	t.Run("burst with HTTP-date Retry-After", func(t *testing.T) {
		t.Parallel()

		headers := http.Header{"Retry-After": []string{now.Add(45 * time.Second).Format(http.TimeFormat)}}
		body := `{"error":{"code":429,"message":"Rate limited"}}`
		f := ClassifyErrorAt(429, headers, []byte(body), "gemini-4-neon", now)
		assert.Equal(t, ClassQuotaBurst, f.Class)
		assert.True(t, f.Retryable)
		assert.Equal(t, 45*time.Second, f.RetryAfter)
	})
}

func TestClassifyError_403_401_400_5xx_AndBodyShapes(t *testing.T) {
	t.Parallel()

	t.Run("403 permission propagation retryable", func(t *testing.T) {
		t.Parallel()

		body := `{"error":{"code":403,` +
			`"message":"Permission denied; propagation of the new permission may take a few minutes."}}`
		f := ClassifyError(403, nil, []byte(body), "gemini-4-hydrogen")
		assert.Equal(t, ClassPermissionPropagation, f.Class)
		assert.True(t, f.Retryable)
		assert.Equal(t, 2*time.Second, f.RetryAfter)
	})

	t.Run("403 scope reconsent from 1-element array google.rpc.Status", func(t *testing.T) {
		t.Parallel()

		body := `[{"error":{"code":403,"message":"Request had insufficient authentication scopes.",` +
			`"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo",` +
			`"reason":"ACCESS_TOKEN_SCOPE_INSUFFICIENT"}]}}]`
		f := ClassifyError(403, nil, []byte(body), "gemini-4-hydrogen")
		assert.Equal(t, ClassScopeReconsent, f.Class)
		assert.Equal(t, "ACCESS_TOKEN_SCOPE_INSUFFICIENT", f.Reason)
		assert.False(t, f.Retryable)
	})

	t.Run("403 client kill switch SERVICE_DISABLED", func(t *testing.T) {
		t.Parallel()

		body := `{"error":{"code":403,"message":"API disabled",` +
			`"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"SERVICE_DISABLED"}]}}`
		f := ClassifyError(403, nil, []byte(body), "gemini-4-hydrogen")
		assert.Equal(t, ClassClientKillSwitch, f.Class)
		assert.False(t, f.Retryable)
	})

	t.Run("403 client kill switch OAuth client not authorized in SSE frame", func(t *testing.T) {
		t.Parallel()

		body := "event: error\n" +
			`data: {"error":{"code":403,"message":"OAuth client is not authorized for this API."}}` + "\n\n"
		f := ClassifyError(403, nil, []byte(body), "gemini-4-hydrogen")
		assert.Equal(t, ClassClientKillSwitch, f.Class)
		assert.False(t, f.Retryable)
	})

	t.Run("403 plan ineligible", func(t *testing.T) {
		t.Parallel()

		body := `{"error":{"code":403,"message":"Caller does not have an active subscription."}}`
		f := ClassifyError(403, nil, []byte(body), "gemini-4-hydrogen")
		assert.Equal(t, ClassPlanIneligible, f.Class)
		assert.False(t, f.Retryable)
	})

	t.Run("402 plan ineligible", func(t *testing.T) {
		t.Parallel()

		body := `{"error":{"code":402,"message":"Payment required"}}`
		f := ClassifyError(402, nil, []byte(body), "gemini-4-hydrogen")
		assert.Equal(t, ClassPlanIneligible, f.Class)
		assert.False(t, f.Retryable)
	})

	t.Run("401 unauthorized retryable", func(t *testing.T) {
		t.Parallel()

		body := `[{"error":{"code":401,"message":"Invalid credentials"}}]`
		f := ClassifyError(401, nil, []byte(body), "gemini-4-hydrogen")
		assert.Equal(t, ClassUnauthorized, f.Class)
		assert.True(t, f.Retryable)
	})

	t.Run("400 unsupported location and model unsupported", func(t *testing.T) {
		t.Parallel()

		locBody := `{"error":{"message":"User location is not supported for the API use."}}`
		fLoc := ClassifyError(400, nil, []byte(locBody), "gemini-4-hydrogen")
		assert.Equal(t, ClassUnsupportedLocation, fLoc.Class)
		assert.False(t, fLoc.Retryable)

		modBody := `{"error":{"message":"This feature isn't supported for this request."}}`
		fMod := ClassifyError(400, nil, []byte(modBody), "gemini-4-hydrogen")
		assert.Equal(t, ClassModelUnsupported, fMod.Class)
		assert.False(t, fMod.Retryable)
	})

	t.Run("503 and 504 transient retryable", func(t *testing.T) {
		t.Parallel()

		f503 := ClassifyError(503, nil, []byte(`{"error":{"message":"Service unavailable"}}`), "gemini-4-hydrogen")
		assert.Equal(t, ClassTransient, f503.Class)
		assert.True(t, f503.Retryable)
		assert.Equal(t, 2*time.Second, f503.RetryAfter)

		f504 := ClassifyError(504, nil, []byte(`Gateway timeout`), "gemini-4-hydrogen")
		assert.Equal(t, ClassTransient, f504.Class)
		assert.True(t, f504.Retryable)
		assert.Equal(t, 2*time.Second, f504.RetryAfter)
	})
}
