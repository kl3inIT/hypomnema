package modelgateway

import (
	"bytes"
	"encoding/json"
	"time"
)

// streamOutput is what a streamed chunk carried, for the time to first token and to first answer token (issue
// #2594). The chunks that count are vLLM's benchmark's (benchmarks/lib/endpoint_request_func.py): a chat delta with
// content, reasoning or a tool call (_choice_has_streamed_output), and a Responses event of _RESPONSES_TOKEN_DELTA_EVENTS.
type streamOutput int

const (
	// outputNone: a role, metadata, usage or an end, no token.
	outputNone streamOutput = iota
	outputReasoning
	// outputAnswer: answer text or a tool call.
	outputAnswer
)

// chatDelta is a chat completion chunk's delta as the gateway reads it. Every field stays raw JSON so an upstream
// that sends content or reasoning in another shape never fails streamChunk's unmarshal and drops usage or
// finish_reason (issue #2605).
type chatDelta struct {
	Role             json.RawMessage `json:"role"`
	Content          json.RawMessage `json:"content"`
	Reasoning        json.RawMessage `json:"reasoning"`
	ReasoningContent json.RawMessage `json:"reasoning_content"`
	ToolCalls        json.RawMessage `json:"tool_calls"`
	FunctionCall     json.RawMessage `json:"function_call"`
}

// output is what the delta carried. Reasoning is checked before an empty content string so a provider that sends
// {"content":"","reasoning_content":"..."} counts as reasoning (issue #2605); a generated token that decodes to
// empty content with no role and no reasoning still counts as an answer (vLLM's empty generated token).
func (d chatDelta) output() streamOutput {
	switch {
	case nonEmpty(d.Content), present(d.ToolCalls), present(d.FunctionCall):
		return outputAnswer
	case nonEmpty(d.Reasoning), nonEmpty(d.ReasoningContent):
		return outputReasoning
	case isEmptyString(d.Content) && isAbsentOrNull(d.Role):
		return outputAnswer
	}

	return outputNone
}

func isAbsentOrNull(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)

	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

func isEmptyString(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte(`""`))
}

func nonEmpty(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)

	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) &&
		!bytes.Equal(trimmed, []byte(`""`)) && !bytes.Equal(trimmed, []byte("[]")) &&
		!bytes.Equal(trimmed, []byte("{}"))
}

func present(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)

	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) && !bytes.Equal(trimmed, []byte("[]"))
}

// responsesOutput is what a Responses event's data carried. vLLM's list leaves out the reasoning summary, which is
// the only reasoning OpenAI's hosted models stream, so it is counted as reasoning here; response.text.delta
// (accepted by codex/stream.go) and image-generation partial events count as answer output (issue #2605).
func responsesOutput(payload []byte) streamOutput {
	if !bytes.Contains(payload, []byte(`.delta"`)) &&
		!bytes.Contains(payload, []byte(`"response.image_generation_call.partial_image"`)) {
		return outputNone
	}

	switch eventType(payload) {
	case "response.output_text.delta", "response.text.delta", "response.refusal.delta",
		"response.function_call_arguments.delta", "response.custom_tool_call_input.delta",
		"response.mcp_call_arguments.delta", "response.code_interpreter_call_code.delta",
		"response.image_generation_call.partial_image":
		return outputAnswer
	case "response.reasoning_text.delta", "response.reasoning_summary_text.delta":
		return outputReasoning
	}

	return outputNone
}

// messagesOutput is what an Anthropic Messages event's data carried: a content_block_delta of text or a tool's
// input is answer, one of thinking is reasoning (Anthropic's streaming docs); vLLM's benchmark has no Messages
// client, so this applies its rule to Anthropic's delta types.
func messagesOutput(payload []byte) streamOutput {
	if !bytes.Contains(payload, []byte(`"content_block_delta"`)) {
		return outputNone
	}

	var event struct {
		Type  string `json:"type"`
		Delta struct {
			Type string `json:"type"`
		} `json:"delta"`
	}

	if json.Unmarshal(payload, &event) != nil || event.Type != "content_block_delta" {
		return outputNone
	}

	switch event.Delta.Type {
	case "text_delta", "input_json_delta":
		return outputAnswer
	case "thinking_delta":
		return outputReasoning
	}

	return outputNone
}

// streamedFrames notes each event of the Anthropic Messages frames the gateway wrote at once, in order.
func (u *Usage) streamedFrames(now time.Time, frames []byte) {
	for line := range bytes.Lines(frames) {
		if payload, ok := bytes.CutPrefix(bytes.TrimSpace(line), []byte("data:")); ok {
			u.streamed(now, messagesOutput(bytes.TrimSpace(payload)))
		}
	}
}
