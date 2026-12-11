package modelgateway

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario (issue #2594): each wire's chunks are told apart as vLLM's benchmark tells them: a role or metadata is no
// token, reasoning is a token before the answer, and answer text or a tool call is the answer.
func TestStreamedChunksAreToldApartByWhatTheyCarry(t *testing.T) {
	t.Parallel()

	chat := func(payload string) streamOutput {
		var chunk streamChunk
		require.NoError(t, json.Unmarshal([]byte(payload), &chunk))

		return chunk.output()
	}

	assert.Equal(t, outputNone, chat(`{"choices":[{"delta":{"role":"assistant","content":""}}]}`), "the opening")
	assert.Equal(t, outputNone, chat(`{"choices":[{"delta":{},"finish_reason":"stop"}]}`))
	assert.Equal(t, outputNone, chat(`{"choices":[],"usage":{"completion_tokens":7}}`))
	assert.Equal(t, outputReasoning, chat(`{"choices":[{"delta":{"reasoning_content":"so"}}]}`))
	assert.Equal(t, outputReasoning, chat(`{"choices":[{"delta":{"reasoning":"so"}}]}`))
	assert.Equal(t, outputReasoning, chat(`{"choices":[{"delta":{"content":"","reasoning_content":"so"}}]}`),
		"empty content next to reasoning is reasoning, not the answer (issue #2605)")
	assert.Equal(t, outputReasoning, chat(`{"choices":[{"delta":{"content":"","reasoning":"so"}}]}`))
	assert.Equal(t, outputReasoning, chat(`{"choices":[{"delta":{"reasoning":{"text":"so"}}}]}`),
		"non-string reasoning does not fail unmarshal (issue #2605)")
	assert.Equal(t, outputAnswer, chat(`{"choices":[{"delta":{"content":"hi"}}]}`))
	assert.Equal(t, outputAnswer, chat(`{"choices":[{"delta":{"content":[{"type":"text","text":"hi"}]}}]}`),
		"non-string content does not fail unmarshal (issue #2605)")
	assert.Equal(t, outputAnswer, chat(`{"choices":[{"delta":{"content":""}}]}`), "a token decoded to nothing")
	assert.Equal(t, outputAnswer, chat(`{"choices":[{"delta":{"tool_calls":[{"index":0}]}}]}`))

	assert.Equal(t, outputNone, responsesOutput([]byte(`{"type":"response.created"}`)))
	assert.Equal(t, outputNone, responsesOutput([]byte(`{"type":"response.content_part.added"}`)))
	assert.Equal(t, outputReasoning, responsesOutput([]byte(`{"type":"response.reasoning_summary_text.delta"}`)))
	assert.Equal(t, outputReasoning, responsesOutput([]byte(` {"type":"response.reasoning_text.delta"}`)))
	assert.Equal(t, outputAnswer, responsesOutput([]byte(`{"type":"response.output_text.delta","delta":"hi"}`)))
	assert.Equal(t, outputAnswer, responsesOutput([]byte(`{"type":"response.text.delta","delta":"hi"}`)))
	assert.Equal(t, outputAnswer, responsesOutput([]byte(`{"type":"response.function_call_arguments.delta"}`)))
	assert.Equal(t, outputAnswer, responsesOutput([]byte(`{"type":"response.image_generation_call.partial_image"}`)))

	assert.Equal(t, outputNone, messagesOutput([]byte(`{"type":"message_start","message":{}}`)))
	assert.Equal(t, outputNone, messagesOutput([]byte(`{"type":"content_block_start","index":0}`)))
	assert.Equal(t, outputReasoning, messagesOutput(
		[]byte(`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"so"}}`)))
	assert.Equal(t, outputNone, messagesOutput(
		[]byte(`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"x"}}`)))
	assert.Equal(t, outputAnswer, messagesOutput(
		[]byte(`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"hi"}}`)))
	assert.Equal(t, outputAnswer, messagesOutput(
		[]byte(`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{"}}`)))
}

// Scenario (issue #2594): a reasoning model's Anthropic stream opens at 100 ms, thinks from 400 ms and answers at
// 2 s. Its time to first token is the first thinking delta; its time to first answer token is the first text. A
// model that does not show its reasoning has no time to first answer token apart from its time to first token.
func TestTheFirstAnswerTokenComesAfterTheReasoning(t *testing.T) {
	t.Parallel()

	start := time.Unix(1_800_000_000, 0)
	at := func(ms int) time.Time { return start.Add(time.Duration(ms) * time.Millisecond) }

	u := Usage{started: start}
	u.streamedFrames(at(100), []byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{}}\n\n"+
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0}\n\n"))
	assert.Nil(t, u.TTFT, "no token yet")

	u.streamedFrames(at(400), []byte("event: content_block_delta\n"+
		"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"so\"}}\n\n"))
	u.streamedFrames(at(2000), []byte("event: content_block_delta\n"+
		"data: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n"))
	u.streamedFrames(at(2500), []byte("event: content_block_delta\n"+
		"data: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"!\"}}\n\n"))

	require.NotNil(t, u.TTFT)
	assert.Equal(t, 400*time.Millisecond, *u.TTFT)
	require.NotNil(t, u.FirstAnswer)
	assert.Equal(t, 2*time.Second, *u.FirstAnswer)

	plain := Usage{started: start}
	plain.streamed(at(100), outputNone)
	plain.streamed(at(700), outputAnswer)
	plain.streamed(at(900), outputAnswer)

	require.NotNil(t, plain.TTFT)
	assert.Equal(t, 700*time.Millisecond, *plain.TTFT)
	assert.Nil(t, plain.FirstAnswer, "no reasoning was shown, so the answer's start is the first token")
}
