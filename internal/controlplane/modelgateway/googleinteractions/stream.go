// Ported from 9router-go (https://github.com/luqman-v1/9router-go), MIT License. Copyright (c) 2024-2026 decolua and contributors. Copyright (c) 2026 Luqmanul Hakim.

package googleinteractions

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// Usage counts the tokens of one Interactions API response in OpenAI Chat Completions fields
// (omp google-interactions.ts:637-643, pi google-interactions.ts:422-435,
// opencode google-interactions.ts:509-548).
type Usage struct {
	PromptTokens        int64          `json:"prompt_tokens"`
	CompletionTokens    int64          `json:"completion_tokens"`
	TotalTokens         int64          `json:"total_tokens"`
	PromptTokensDetails *PromptDetails `json:"prompt_tokens_details,omitempty"`
	CompletionDetails   *OutputDetails `json:"completion_tokens_details,omitempty"`
}

// PromptDetails breaks down cached prompt tokens.
type PromptDetails struct {
	CachedTokens int64 `json:"cached_tokens"`
}

// OutputDetails breaks down reasoning/thought tokens.
type OutputDetails struct {
	ReasoningTokens int64 `json:"reasoning_tokens"`
}

type openStepKind int

const (
	stepThought openStepKind = iota + 1
	stepText
	stepCall
)

type openStep struct {
	kind      openStepKind
	signature string
	summary   strings.Builder
	callIndex int
}

type streamedToolCall struct {
	id        string
	name      string
	signature string
	arguments strings.Builder
	kept      bool
}

// Stream translates Google Interactions API SSE events (`step.start`, `step.delta`,
// `step.stop`, `interaction.completed`, `error`, `[DONE]`) into OpenAI Chat Completions
// SSE chunks and accumulates the full completion for non-streaming callers.
type Stream struct {
	id            string
	created       int64
	model         string
	upstreamModel string
	names         Names
	interactionID string

	roleSent         bool
	open             map[int]*openStep
	calls            []*streamedToolCall
	usedCallIDs      map[string]bool
	content          strings.Builder
	reasoning        strings.Builder
	reasoningDetails []reasoningDetail
	finish           string
	usage            *Usage
	failure          *Failure
	keep             func(model, callID, signature string)
	lastSignature    string
}

// NewStream returns a translator for one Interactions API stream.
func NewStream(id string, created int64, model string, names Names) *Stream {
	return &Stream{
		id:          id,
		created:     created,
		model:       model,
		names:       names,
		open:        map[int]*openStep{},
		usedCallIDs: map[string]bool{},
	}
}

// WithUpstreamModel sets the upstream Google model ID used to tag thought
// signatures for same-model replay while keeping `model` on OpenAI responses.
func (s *Stream) WithUpstreamModel(model string) *Stream {
	s.upstreamModel = strings.TrimSpace(model)

	return s
}

func (s *Stream) signatureModel() string {
	if s.upstreamModel != "" {
		return s.upstreamModel
	}

	return s.model
}

// KeepSignatures registers a callback invoked with the upstream model, tool call ID,
// and thought signature.
func (s *Stream) KeepSignatures(keep func(model, callID, signature string)) { s.keep = keep }

// Finished reports whether `interaction.completed` has ended the stream.
func (s *Stream) Finished() bool { return s.finish != "" }

// Failed returns the in-stream error reported by Google, or nil.
func (s *Stream) Failed() *Failure { return s.failure }

// InteractionID returns the Google interaction ID if reported in the stream.
func (s *Stream) InteractionID() string { return s.interactionID }

// Usage returns the translated token usage if reported by the stream.
func (s *Stream) Usage() *Usage { return s.usage }

type sseEvent struct {
	EventType   string         `json:"event_type"`
	Index       *int           `json:"index"`
	Step        *streamedStep  `json:"step"`
	Delta       *streamedDelta `json:"delta"`
	Usage       *rawUsage      `json:"usage"`
	Interaction *struct {
		ID     string          `json:"id"`
		Model  string          `json:"model"`
		Status string          `json:"status"`
		Usage  *rawUsage       `json:"usage"`
		Error  json.RawMessage `json:"error"`
		Errors []struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
	} `json:"interaction"`
	Error json.RawMessage `json:"error"`
}

type streamedStep struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
	Signature string          `json:"signature"`
	Summary   []struct {
		Text string `json:"text"`
	} `json:"summary"`
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

type streamedDelta struct {
	Type    string `json:"type"`
	Text    string `json:"text"`
	Content *struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	Signature string `json:"signature"`
	Arguments string `json:"arguments"`
}

type rawUsage struct {
	TotalTokens        int64 `json:"total_tokens"`
	TotalInputTokens   int64 `json:"total_input_tokens"`
	TotalCachedTokens  int64 `json:"total_cached_tokens"`
	TotalOutputTokens  int64 `json:"total_output_tokens"`
	TotalThoughtTokens int64 `json:"total_thought_tokens"`
}

// Event consumes the data payload of one SSE frame and returns zero or more
// OpenAI Chat Completions JSON chunks.
func (s *Stream) Event(data []byte) [][]byte {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("[DONE]")) {
		return nil
	}

	if s.Finished() || s.failure != nil {
		return nil
	}

	var ev sseEvent
	if json.Unmarshal(trimmed, &ev) != nil {
		return nil
	}

	switch ev.EventType {
	case "interaction.created":
		if ev.Interaction != nil {
			if ev.Interaction.ID != "" {
				s.interactionID = ev.Interaction.ID
			}

			if s.upstreamModel == "" && strings.TrimSpace(ev.Interaction.Model) != "" {
				s.upstreamModel = strings.TrimSpace(ev.Interaction.Model)
			}
		}

		return nil
	case "interaction.status_update":
		if ev.Usage != nil {
			s.usage = mapUsage(ev.Usage)
		}

		return nil
	case "step.start":
		if ev.Index == nil || ev.Step == nil {
			return nil
		}

		return s.handleStart(*ev.Index, ev.Step)
	case "step.delta":
		if ev.Index == nil || ev.Delta == nil {
			return nil
		}

		return s.handleDelta(*ev.Index, ev.Delta)
	case "step.stop":
		if ev.Index == nil {
			return nil
		}

		return s.handleStop(*ev.Index)
	case "interaction.completed":
		return s.handleCompleted(ev)
	case "error":
		out := s.closeAll()
		s.failure = parseStreamError(ev.Error)

		return out
	default:
		return nil
	}
}

func (s *Stream) handleStart(index int, step *streamedStep) [][]byte {
	if _, exists := s.open[index]; exists {
		return nil
	}

	open, out := s.openStep(index, step.Type, step)
	if open == nil {
		return out
	}

	switch open.kind {
	case stepThought:
		if step.Signature != "" {
			open.signature = step.Signature
			s.lastSignature = step.Signature
		}

		for _, part := range step.Summary {
			if part.Text != "" {
				open.summary.WriteString(part.Text)
				s.reasoning.WriteString(part.Text)
				out = append(out, s.chunk(object{"reasoning_content": part.Text}, ""))
			}
		}
	case stepText:
		for _, part := range step.Content {
			if part.Text != "" {
				s.content.WriteString(part.Text)
				out = append(out, s.chunk(object{"content": part.Text}, ""))
			}
		}
	case stepCall:
		if step.Signature != "" {
			s.calls[open.callIndex].signature = step.Signature
			s.lastSignature = step.Signature
		}
	}

	return out
}

func (s *Stream) openStep(index int, stepType string, step *streamedStep) (*openStep, [][]byte) {
	switch stepType {
	case "thought":
		st := &openStep{kind: stepThought}
		s.open[index] = st

		return st, nil
	case "model_output":
		st := &openStep{kind: stepText}
		s.open[index] = st

		return st, nil
	case "function_call":
		var name, providedID string
		if step != nil {
			name = step.Name
			providedID = step.ID
		}

		callID := providedID
		if callID == "" || s.usedCallIDs[callID] {
			callID = fmt.Sprintf("call_%s_%d", s.id, len(s.calls))
		}

		s.usedCallIDs[callID] = true

		initialArgs := initialToolArguments(step)
		call := &streamedToolCall{
			id:   callID,
			name: s.names.Original(name),
		}
		if initialArgs != "" {
			call.arguments.WriteString(initialArgs)
		}

		callIdx := len(s.calls)
		s.calls = append(s.calls, call)

		st := &openStep{kind: stepCall, callIndex: callIdx}
		s.open[index] = st

		chunk := s.chunk(object{
			"tool_calls": []object{{
				"index": callIdx,
				"id":    call.id,
				"type":  "function",
				"function": object{
					"name":      call.name,
					"arguments": initialArgs,
				},
			}},
		}, "")

		return st, [][]byte{chunk}
	default:
		return nil, nil
	}
}

func initialToolArguments(step *streamedStep) string {
	if step == nil || len(step.Arguments) == 0 {
		return ""
	}

	trimmed := bytes.TrimSpace(step.Arguments)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("{}")) {
		return ""
	}

	return string(trimmed)
}

func (s *Stream) handleDelta(index int, delta *streamedDelta) [][]byte {
	var out [][]byte

	open, exists := s.open[index]
	if !exists {
		// Infer step kind if a delta arrives before step.start (omp google-interactions.ts:721-733).
		inferred := inferStepType(delta.Type)
		if inferred == "" {
			return nil
		}

		open, out = s.openStep(index, inferred, nil)
		if open == nil {
			return out
		}
	}

	switch delta.Type {
	case "thought_summary":
		if open.kind == stepThought && delta.Content != nil && delta.Content.Text != "" {
			open.summary.WriteString(delta.Content.Text)
			s.reasoning.WriteString(delta.Content.Text)
			out = append(out, s.chunk(object{"reasoning_content": delta.Content.Text}, ""))
		}
	case "thought_signature":
		if delta.Signature != "" {
			open.signature += delta.Signature
			s.lastSignature = open.signature

			if open.kind == stepCall {
				s.calls[open.callIndex].signature = open.signature
			}
		}
	case "text":
		if open.kind == stepText && delta.Text != "" {
			s.content.WriteString(delta.Text)
			out = append(out, s.chunk(object{"content": delta.Text}, ""))
		}
	case "arguments_delta":
		if open.kind == stepCall && delta.Arguments != "" {
			call := s.calls[open.callIndex]
			call.arguments.WriteString(delta.Arguments)
			out = append(out, s.chunk(object{
				"tool_calls": []object{{
					"index":    open.callIndex,
					"function": object{"arguments": delta.Arguments},
				}},
			}, ""))
		}
	}

	return out
}

func inferStepType(deltaType string) string {
	switch deltaType {
	case "text":
		return "model_output"
	case "arguments_delta":
		return "function_call"
	case "thought_summary", "thought_signature":
		return "thought"
	default:
		return ""
	}
}

func (s *Stream) handleStop(index int) [][]byte {
	open, exists := s.open[index]
	if !exists {
		return nil
	}

	delete(s.open, index)

	switch open.kind {
	case stepThought:
		return s.finalizeThought(open)
	case stepText:
		return nil
	case stepCall:
		s.finalizeCall(s.calls[open.callIndex])
	}

	return nil
}

func (s *Stream) finalizeThought(step *openStep) [][]byte {
	if !IsValidThoughtSignature(step.signature) {
		return nil
	}

	detail := reasoningDetail{
		Type:      "reasoning.text",
		Text:      step.summary.String(),
		Signature: step.signature,
		Format:    ReasoningDetailFormat,
		Model:     s.signatureModel(),
		Index:     len(s.reasoningDetails),
	}
	s.reasoningDetails = append(s.reasoningDetails, detail)

	return [][]byte{s.chunk(object{"reasoning_details": []reasoningDetail{detail}}, "")}
}

func (s *Stream) closeAll() [][]byte {
	if len(s.open) == 0 {
		return nil
	}

	indices := make([]int, 0, len(s.open))
	for idx := range s.open {
		indices = append(indices, idx)
	}

	slices.Sort(indices)

	var out [][]byte
	for _, idx := range indices {
		out = append(out, s.handleStop(idx)...)
	}

	return out
}

func (s *Stream) finalizeCall(call *streamedToolCall) {
	if call.arguments.Len() == 0 {
		call.arguments.WriteString("{}")
	}

	if call.kept || s.keep == nil {
		return
	}

	sig := call.signature
	if sig == "" {
		sig = s.lastSignature
	}

	if sig != "" {
		s.keep(s.signatureModel(), call.id, sig)
		call.kept = true
	}
}

func (s *Stream) handleCompleted(ev sseEvent) [][]byte {
	out := s.closeAll()

	if ev.Interaction == nil {
		s.failure = &Failure{
			Status:  http.StatusBadGateway,
			Code:    "upstream_error",
			Message: "interaction.completed arrived without interaction payload",
			Class:   ClassUpstream,
		}

		return nil
	}

	if ev.Interaction.ID != "" {
		s.interactionID = ev.Interaction.ID
	}

	if ev.Interaction.Usage != nil {
		s.usage = mapUsage(ev.Interaction.Usage)
	}

	switch ev.Interaction.Status {
	case "completed":
		if len(s.calls) > 0 {
			s.finish = "tool_calls"
		} else {
			s.finish = "stop"
		}
	case "requires_action":
		s.finish = "tool_calls"
	case "incomplete":
		s.finish = "length"
	default:
		if len(ev.Interaction.Error) > 0 && string(ev.Interaction.Error) != "null" {
			s.failure = parseStreamError(ev.Interaction.Error)
			return nil
		}

		msg := fmt.Sprintf("interaction ended with status %s", ev.Interaction.Status)
		code := "upstream_error"
		status := http.StatusBadGateway

		var msgs []string
		for _, e := range ev.Interaction.Errors {
			if strings.TrimSpace(e.Message) != "" {
				msgs = append(msgs, strings.TrimSpace(e.Message))
			}

			if code == "upstream_error" && strings.TrimSpace(e.Code) != "" {
				code = strings.TrimSpace(e.Code)
				if mapped, ok := googleRPCStatus[code]; ok {
					status = mapped
				}
			}
		}

		if len(msgs) > 0 {
			msg = strings.Join(msgs, "; ")
		}

		s.failure = &Failure{
			Status:  status,
			Code:    code,
			Message: msg,
			Class:   ClassUpstream,
		}

		return nil
	}

	// Ensure any tool call finalized before its signature arrived still notifies keep.
	for _, call := range s.calls {
		s.finalizeCall(call)
	}

	out = append(out, s.chunk(object{}, s.finish))

	if s.usage != nil {
		out = append(out, mustJSON(object{
			"id":      s.id,
			"object":  "chat.completion.chunk",
			"created": s.created,
			"model":   s.model,
			"choices": []any{},
			"usage":   s.usage,
		}))
	}

	return out
}

func mapUsage(raw *rawUsage) *Usage {
	if raw == nil {
		return nil
	}

	u := &Usage{
		PromptTokens:     raw.TotalInputTokens,
		CompletionTokens: raw.TotalOutputTokens + raw.TotalThoughtTokens,
		TotalTokens:      raw.TotalTokens,
	}
	if u.TotalTokens == 0 {
		u.TotalTokens = u.PromptTokens + u.CompletionTokens
	}

	if raw.TotalCachedTokens > 0 {
		u.PromptTokensDetails = &PromptDetails{CachedTokens: raw.TotalCachedTokens}
	}

	if raw.TotalThoughtTokens > 0 {
		u.CompletionDetails = &OutputDetails{ReasoningTokens: raw.TotalThoughtTokens}
	}

	return u
}

func (s *Stream) chunk(delta object, finish string) []byte {
	if !s.roleSent {
		delta["role"] = "assistant"
		s.roleSent = true
	}

	choice := object{"index": 0, "delta": delta, "finish_reason": nil}
	if finish != "" {
		choice["finish_reason"] = finish
	}

	return mustJSON(object{
		"id":      s.id,
		"object":  "chat.completion.chunk",
		"created": s.created,
		"model":   s.model,
		"choices": []any{choice},
	})
}

// Completion returns the complete non-streaming OpenAI Chat Completions JSON response.
// Meaningful after Finished() is true.
func (s *Stream) Completion() []byte {
	message := object{"role": "assistant", "content": nil}
	if s.content.Len() > 0 {
		message["content"] = s.content.String()
	}

	if s.reasoning.Len() > 0 {
		message["reasoning_content"] = s.reasoning.String()
	}

	if len(s.reasoningDetails) > 0 {
		message["reasoning_details"] = s.reasoningDetails
	}

	if len(s.calls) > 0 {
		calls := make([]object, 0, len(s.calls))
		for _, c := range s.calls {
			args := c.arguments.String()
			if args == "" {
				args = "{}"
			}

			calls = append(calls, object{
				"id":   c.id,
				"type": "function",
				"function": object{
					"name":      c.name,
					"arguments": args,
				},
			})
		}

		message["tool_calls"] = calls
	}

	answer := object{
		"id":      s.id,
		"object":  "chat.completion",
		"created": s.created,
		"model":   s.model,
		"choices": []any{object{
			"index":         0,
			"message":       message,
			"finish_reason": s.finish,
		}},
	}
	if s.usage != nil {
		answer["usage"] = s.usage
	}

	return mustJSON(answer)
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return []byte(`{}`)
	}

	return b
}
