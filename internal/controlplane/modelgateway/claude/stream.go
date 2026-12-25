package claude

import (
	"encoding/json"
	"maps"
	"strconv"
	"strings"
	"time"
)

// The Messages event stream turned into OpenAI chat chunks (9router-go
// translator/claude_response.go, executor/claude_messages.go). A text block
// becomes content, a thinking block reasoning_content and reasoning_details
// entries with its signature (reasoning.go), a tool_use block a tool call
// whose name is the client's again. The last event carries the usage and
// the stop reason: the finish chunk, then one chunk with no choices and the
// usage, as the Codex stream ends (issue #389). Without it the gateway's meter
// would estimate the answer and see no cache.

// Failure is an error from Anthropic, in the chat format's shape.
type Failure struct {
	Status  int
	Type    string
	Code    string
	Message string
	// Detail is Anthropic's error.details.error_code, when it gives one.
	Detail   string
	ResetsAt time.Time
}

// Usage counts the tokens of one answer.
type Usage struct {
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	TotalTokens      int64 `json:"total_tokens"`
	PromptDetails    struct {
		CachedTokens int64 `json:"cached_tokens"`
		// CacheCreation is the part of the cache write that lasts an hour
		// (issue #448), where LiteLLM's usage carries it
		// (prompt_tokens_details.cache_creation_token_details).
		CacheCreation *CacheCreation `json:"cache_creation_token_details,omitempty"`
	} `json:"prompt_tokens_details"`
	// CacheCreationInputTokens is what was written to the cache, part of the
	// prompt; outside OpenAI's shape, as LiteLLM and 9router-go carry it.
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens,omitempty"`
	// ThinkingDropped counts the input_transformations entries saying Claude
	// left an earlier thinking block unread (issue #2528), for the meter.
	ThinkingDropped *int64 `json:"thinking_dropped,omitempty"`
}

// CacheCreation splits a cache write by how long it lasts, in LiteLLM's
// names (CacheCreationTokenDetails); only the one-hour part is carried.
type CacheCreation struct {
	Ephemeral1hInputTokens int64 `json:"ephemeral_1h_input_tokens"`
}

// Stream turns Anthropic's Messages events into chat chunks.
type Stream struct {
	id      string
	created int64
	model   string
	names   Names

	// blocks maps a Messages content block index to the tool-call index it
	// opened, or -1 for text and thinking.
	blocks map[int]int
	calls  int

	finish  string
	failure *Failure
	usage   *Usage
	// messageID is the upstream message id from message_start, committed to
	// continuity once the answer completes.
	messageID string
	// text and reason gather the whole answer for a non-streaming client.
	text   strings.Builder
	reason strings.Builder
	tools  []toolCall
	// producer is the model that wrote the answer (message_start), and
	// details the answer's thinking blocks as reasoning_details entries, by
	// their block index in thinking.
	producer string
	details  []*reasoningDetail
	thinking map[int]*reasoningDetail
	// transformations is what Claude says it did to the request's history
	// (input_transformations), returned to the caller as it came; nil when
	// the answer named none.
	transformations json.RawMessage
}

type toolCall struct {
	id   string
	name string
	args strings.Builder
}

// NewStream starts a translation. names turns a tool's disguised name back
// into the client's.
func NewStream(id string, created int64, model string, names Names) *Stream {
	return &Stream{
		id: id, created: created, model: model, names: names, blocks: map[int]int{}, thinking: map[int]*reasoningDetail{},
	}
}

// Finished reports whether Anthropic ended the answer.
func (s *Stream) Finished() bool { return s.finish != "" }

// Failed reports an error inside the stream.
func (s *Stream) Failed() *Failure { return s.failure }

// MessageID is the upstream message id seen in message_start.
func (s *Stream) MessageID() string { return s.messageID }

type messagesEvent struct {
	Type    string `json:"type"`
	Index   int    `json:"index"`
	Message struct {
		ID                   string          `json:"id"`
		Model                string          `json:"model"`
		Usage                rawUsage        `json:"usage"`
		Role                 string          `json:"role"`
		InputTransformations json.RawMessage `json:"input_transformations"`
	} `json:"message"`
	ContentBlock struct {
		Type      string          `json:"type"`
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		Input     json.RawMessage `json:"input"`
		Thinking  string          `json:"thinking"`
		Signature string          `json:"signature"`
		Data      string          `json:"data"`
	} `json:"content_block"`
	Delta struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		Thinking    string `json:"thinking"`
		Signature   string `json:"signature"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Usage rawUsage `json:"usage"`
	Error *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

type rawUsage struct {
	InputTokens        int64 `json:"input_tokens"`
	OutputTokens       int64 `json:"output_tokens"`
	CacheReadInput     int64 `json:"cache_read_input_tokens"`
	CacheCreationInput int64 `json:"cache_creation_input_tokens"`
	// CacheCreation splits the write by its lifetime; the gateway reads the
	// one-hour part (issue #448), as Coder's aibridge reads
	// CacheCreation.Ephemeral1hInputTokens.
	CacheCreation struct {
		Ephemeral1hInput int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
	// ServerToolUse counts the model's own web searches (issue #723), as LiteLLM reads
	// usage.server_tool_use.web_search_requests (llms/anthropic/cost_calculation.py:71-95).
	ServerToolUse struct {
		WebSearchRequests int64 `json:"web_search_requests"`
	} `json:"server_tool_use"`
}

// Event turns one Messages event's data into the chat chunks it stands for.
func (s *Stream) Event(data []byte) [][]byte {
	var e messagesEvent
	if json.Unmarshal(data, &e) != nil {
		return nil
	}

	switch e.Type {
	case "message_start":
		s.messageID = e.Message.ID
		s.producer = e.Message.Model
		s.recordUsage(e.Message.Usage)

		if t := e.Message.InputTransformations; len(t) > 0 && string(t) != "null" {
			s.transformations = t
			dropped := countDropped(t)
			s.usage.ThinkingDropped = &dropped
		}

		return nil
	case "content_block_start":
		return s.blockStart(e)
	case "content_block_delta":
		return s.blockDelta(e)
	case "message_delta":
		s.recordUsage(e.Usage)

		if e.Delta.StopReason != "" {
			s.finish = finishReason(e.Delta.StopReason)

			return append(s.finishChunk(), s.usageChunk()...)
		}

		return nil
	case "message_stop":
		if s.finish == "" {
			s.finish = "stop"
		}

		return nil
	case "error":
		if e.Error != nil {
			s.failure = &Failure{Status: 502, Type: e.Error.Type, Code: e.Error.Type, Message: e.Error.Message}
		}

		return nil
	default:
		return nil
	}
}

func (s *Stream) blockStart(e messagesEvent) [][]byte {
	switch e.ContentBlock.Type {
	case "text":
		s.blocks[e.Index] = -1

		return nil
	case "thinking":
		s.blocks[e.Index] = -1
		empty := ""
		s.openDetail(e.Index, &reasoningDetail{Type: "reasoning.text", Text: &empty})

		if e.ContentBlock.Thinking == "" && e.ContentBlock.Signature == "" {
			return nil
		}

		return s.thinkingDelta(e.Index, e.ContentBlock.Thinking, e.ContentBlock.Signature)
	case "redacted_thinking":
		s.blocks[e.Index] = -1
		d := &reasoningDetail{Type: "reasoning.encrypted", Data: e.ContentBlock.Data}
		s.openDetail(e.Index, d)

		return s.chunk(item{"reasoning_details": []any{*d}}, "")
	case "tool_use":
		at := s.calls
		s.calls++
		s.blocks[e.Index] = at

		name := s.names.Original(e.ContentBlock.Name)
		s.tools = append(s.tools, toolCall{id: e.ContentBlock.ID, name: name})

		return s.chunk(item{"tool_calls": []any{item{
			"index": at, "id": e.ContentBlock.ID, "type": "function",
			"function": item{"name": name, "arguments": ""},
		}}}, "")
	default:
		s.blocks[e.Index] = -1

		return nil
	}
}

func (s *Stream) blockDelta(e messagesEvent) [][]byte {
	switch e.Delta.Type {
	case "text_delta":
		if e.Delta.Text == "" {
			return nil
		}

		s.text.WriteString(e.Delta.Text)

		return s.chunk(item{"content": e.Delta.Text}, "")
	case "thinking_delta":
		if e.Delta.Thinking == "" {
			return nil
		}

		return s.thinkingDelta(e.Index, e.Delta.Thinking, "")
	case "signature_delta":
		if e.Delta.Signature == "" {
			return nil
		}

		return s.thinkingDelta(e.Index, "", e.Delta.Signature)
	case "input_json_delta":
		at, ok := s.blocks[e.Index]
		if !ok || at < 0 || e.Delta.PartialJSON == "" {
			return nil
		}

		if at < len(s.tools) {
			s.tools[at].args.WriteString(e.Delta.PartialJSON)
		}

		return s.chunk(item{"tool_calls": []any{item{
			"index": at, "function": item{"arguments": e.Delta.PartialJSON},
		}}}, "")
	default:
		return nil
	}
}

// openDetail starts the reasoning_details entry of the thinking block at index.
func (s *Stream) openDetail(index int, d *reasoningDetail) {
	d.Format, d.Model, d.Index = ReasoningFormat, s.producer, index
	s.thinking[index] = d
	s.details = append(s.details, d)
}

// thinkingDelta adds text or a signature to the thinking block at index, and
// streams the part as a reasoning_details entry pi merges by its index; the
// text also as reasoning_content, for a client that only shows it.
func (s *Stream) thinkingDelta(index int, text, signature string) [][]byte {
	d, ok := s.thinking[index]
	if !ok {
		empty := ""
		d = &reasoningDetail{Type: "reasoning.text", Text: &empty}
		s.openDetail(index, d)
	}

	part := reasoningDetail{
		Type: d.Type, Text: &text, Signature: signature, Format: d.Format, Model: d.Model, Index: index,
	}
	if d.Text != nil {
		joined := *d.Text + text
		d.Text = &joined
	}

	d.Signature += signature

	delta := item{"reasoning_details": []any{part}}

	if text != "" {
		s.reason.WriteString(text)
		delta["reasoning_content"] = text
	}

	return s.chunk(delta, "")
}

func (s *Stream) recordUsage(u rawUsage) {
	if s.usage == nil {
		s.usage = &Usage{}
	}

	if u.InputTokens > 0 {
		s.usage.PromptTokens = u.InputTokens + u.CacheReadInput + u.CacheCreationInput
		s.usage.PromptDetails.CachedTokens = u.CacheReadInput
		s.usage.CacheCreationInputTokens = u.CacheCreationInput

		// message_delta repeats the counts but carries no cache_creation, so
		// the one-hour part message_start gave is kept unless an event names
		// its own (issue #448).
		if u.CacheCreation.Ephemeral1hInput > 0 {
			s.usage.PromptDetails.CacheCreation = &CacheCreation{Ephemeral1hInputTokens: u.CacheCreation.Ephemeral1hInput}
		}
	}

	if u.OutputTokens > 0 {
		s.usage.CompletionTokens = u.OutputTokens
	}

	s.usage.TotalTokens = s.usage.PromptTokens + s.usage.CompletionTokens
}

// usageChunk is the last chunk of a stream: no choices, the usage
// (OpenAI's stream_options.include_usage; codex/stream.go). None when the
// answer named no usage.
func (s *Stream) usageChunk() [][]byte {
	if s.usage == nil {
		return nil
	}

	frame := item{
		"id": s.id, "object": "chat.completion.chunk", "created": s.created, "model": s.model,
		"choices": []any{}, "usage": s.usage,
	}

	out, err := json.Marshal(frame)
	if err != nil {
		return nil
	}

	return [][]byte{out}
}

// finishChunk ends the answer and carries Claude's input_transformations: a
// caller that did not ask for usage never sees the usage chunk, which the
// gateway drops for it (#2528 row 3).
func (s *Stream) finishChunk() [][]byte {
	var extra item
	if s.transformations != nil {
		extra = item{"input_transformations": s.transformations}
	}

	return s.frame(item{}, s.finish, extra)
}

// chunk is one chat completion chunk with the delta and, at the end, the
// finish reason.
func (s *Stream) chunk(delta item, finish string) [][]byte {
	return s.frame(delta, finish, nil)
}

func (s *Stream) frame(delta item, finish string, extra item) [][]byte {
	choice := item{"index": 0, "delta": delta}
	if finish != "" {
		choice["finish_reason"] = finish
	} else {
		choice["finish_reason"] = nil
	}

	frame := item{
		"id": s.id, "object": "chat.completion.chunk", "created": s.created, "model": s.model,
		"choices": []any{choice},
	}
	maps.Copy(frame, extra)

	out, err := json.Marshal(frame)
	if err != nil {
		return nil
	}

	return [][]byte{out}
}

// Completion is the whole answer as one chat completion, for a client that
// did not ask for a stream.
func (s *Stream) Completion() []byte {
	message := item{"role": "assistant", "content": nil}

	if s.text.Len() > 0 {
		message["content"] = s.text.String()
	}

	if s.reason.Len() > 0 {
		message["reasoning_content"] = s.reason.String()
	}

	if len(s.details) > 0 {
		details := make([]reasoningDetail, 0, len(s.details))
		for _, d := range s.details {
			details = append(details, *d)
		}

		message["reasoning_details"] = details
	}

	if len(s.tools) > 0 {
		calls := make([]any, 0, len(s.tools))
		for i, t := range s.tools {
			args := t.args.String()
			if args == "" {
				args = "{}"
			}

			calls = append(calls, item{
				"index": i, "id": t.id, "type": "function",
				"function": item{"name": t.name, "arguments": args},
			})
		}

		message["tool_calls"] = calls
	}

	finish := s.finish
	if finish == "" {
		finish = "stop"
	}

	body := item{
		"id": s.id, "object": "chat.completion", "created": s.created, "model": s.model,
		"choices": []any{item{"index": 0, "message": message, "finish_reason": finish}},
	}

	if s.usage != nil {
		body["usage"] = s.usage
	}

	if s.transformations != nil {
		body["input_transformations"] = s.transformations
	}

	out, _ := json.Marshal(body) //nolint:errchkjson // maps of simple values

	return out
}

// finishReason maps a Messages stop_reason to a chat finish_reason.
func finishReason(reason string) string {
	switch reason {
	case "tool_use":
		return "tool_calls"
	case "max_tokens", "schema_enforcement_failed":
		// Output that never matched its schema is not a whole answer; Anthropic's own chat completions API says
		// length for it (docs, structured outputs, output that never matches; issue #2890).
		return "length"
	case "refusal":
		return "content_filter"
	default: // end_turn, stop_sequence
		return "stop"
	}
}

// ParseFailure reads an error answer of Anthropic's. A 429 whose reset headers
// the adapter read is given a ResetsAt there.
func ParseFailure(status int, body []byte) *Failure {
	f := &Failure{Status: status, Type: typeOf(status), Code: "upstream_error"}

	var envelope struct {
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
			Details struct {
				ErrorCode string `json:"error_code"`
			} `json:"details"`
		} `json:"error"`
	}

	if json.Unmarshal(body, &envelope) == nil && envelope.Error.Type != "" {
		f.Detail = envelope.Error.Details.ErrorCode
		f.Type = envelope.Error.Type
		f.Code = envelope.Error.Type
		f.Message = envelope.Error.Message
	}

	if f.Message == "" {
		f.Message = strings.TrimSpace(string(body))
	}

	return f
}

func typeOf(status int) string {
	switch {
	case status == 429:
		return "rate_limit_error"
	case status == 401 || status == 403:
		return "authentication_error"
	case status >= 500:
		return "api_error"
	default:
		return "invalid_request_error"
	}
}

// RetrySeconds reads a Retry-After header value as whole seconds.
func RetrySeconds(header string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(header))
	if err != nil || n < 0 {
		return 0, false
	}

	return n, true
}
