// Ported from 9router-go (https://github.com/luqman-v1/9router-go), MIT License. Copyright (c) 2024-2026 decolua and contributors. Copyright (c) 2026 Luqmanul Hakim.

// Package googleinteractions translates between OpenAI Chat Completions format
// and Google's Interactions API (`POST /v1beta/interactions:createPerUserQuota`)
// used by Google AI Ultra per-user quota subscriptions. It is pure and holds no
// network code (issue #2533).
//
// Primary references studied on 2026-12-10
// (docs/research/2026-12-10-google-ai-ultra-provider.md):
//   - omp (can1357/oh-my-pi, 925afcc839): packages/ai/src/providers/google-interactions.ts
//   - pi (badlogic/pi-mono, b097416cc): packages/ai/src/api/google-interactions.ts,
//     google-interactions-errors.ts
//   - opencode (anomalyco/opencode, ed4b4676): packages/ai/src/protocols/google-interactions.ts,
//     packages/core/src/plugin/provider/google-ai-plan.ts
package googleinteractions

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const (
	// DefaultBaseURL is the Interactions API base URL including API version
	// (omp google-interactions.ts:59, opencode google-interactions.ts:35).
	DefaultBaseURL = "https://generativelanguage.googleapis.com/v1beta"
	// PerUserQuotaPath is the per-user quota endpoint path. Standard /interactions
	// rejects per-user quota OAuth tokens with 403 ACCESS_TOKEN_SCOPE_INSUFFICIENT
	// (omp google-interactions.ts:64, pi google-interactions.ts:111).
	PerUserQuotaPath = "/interactions:createPerUserQuota"
	// SkipSignature is the Google-documented sentinel sent when replaying a
	// function call whose turn has no valid thought signature
	// (omp google-interactions.ts:52, pi google-interactions.ts:246, opencode google-interactions.ts:34).
	SkipSignature = "skip_thought_signature_validator"
	// packedSignaturePrefix is 9router-go's per-call packed thought signature
	// format: "gaip1:<thought,thought>:<own>" (9router-go google_ai_plan.go:70).
	packedSignaturePrefix = "gaip1:"
	// ReasoningDetailFormat tags signed Interactions thought steps inside OpenAI
	// Chat Completions `reasoning_details` entries so pi and omp preserve them
	// verbatim across turns while filtering out other vendors' reasoning entries.
	ReasoningDetailFormat = "google-interactions-v1"
	// MaxOutputTokens is the maximum output token limit for the Google AI Ultra catalog
	// (omp google-ai-ultra.kdl, pi catalog/providers/google-ai-ultra.ts).
	MaxOutputTokens = 65536

	maxNameBytes = 64
)

// base64SignaturePattern matches well-formed standard base64 thought signatures
// (Google TYPE_BYTES; omp google-shared.ts:148-158).
var base64SignaturePattern = regexp.MustCompile(`^[A-Za-z0-9+/]+={0,2}$`)

// IsValidThoughtSignature reports whether sig is well-formed base64, the only
// non-sentinel form Google accepts back for thought signatures (omp google-shared.ts:154-158).
func IsValidThoughtSignature(sig string) bool {
	if len(sig) == 0 || len(sig)%4 != 0 {
		return false
	}

	return base64SignaturePattern.MatchString(sig)
}

// Options configures request translation for a Google Interactions call.
type Options struct {
	// Model is the upstream Gemini model ID (required).
	Model string
	// ThinkingLevel overrides the effort derived from the chat body when non-empty.
	ThinkingLevel string
	// HideThinkingSummary omits thinking_summaries: "auto" when true
	// (omp google-interactions.ts:70,304).
	HideThinkingSummary bool
	// Signatures returns a cached thought signature for (upstream model, tool call ID), or "" if none.
	Signatures func(model, callID string) string
}

// Request is a translated Interactions API request body and its tool name reverse map.
type Request struct {
	Body  []byte
	Names Names
}

// Names maps sanitized function names sent to Google back to the client's original names.
type Names map[string]string

// Original returns the client's original function name for a name returned by Google.
func (n Names) Original(sent string) string {
	if original, ok := n[sent]; ok {
		return original
	}

	return sent
}

type object = map[string]any

type chatToolCall struct {
	ID               string `json:"id"`
	ThoughtSignature string `json:"thought_signature"`
	ExtraContent     *struct {
		Google *struct {
			ThoughtSignature string `json:"thought_signature"`
		} `json:"google"`
	} `json:"extra_content"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type reasoningDetail struct {
	Type      string `json:"type"`
	Text      string `json:"text"`
	Signature string `json:"signature,omitempty"`
	Format    string `json:"format,omitempty"`
	Model     string `json:"model,omitempty"`
	Index     int    `json:"index"`
}

type chatMessage struct {
	Role             string            `json:"role"`
	Content          json.RawMessage   `json:"content"`
	ReasoningContent string            `json:"reasoning_content"`
	Reasoning        string            `json:"reasoning"`
	ReasoningDetails []reasoningDetail `json:"reasoning_details"`
	ThoughtSignature string            `json:"thought_signature"`
	Name             string            `json:"name"`
	ToolCallID       string            `json:"tool_call_id"`
	IsError          bool              `json:"is_error"`
	ToolCalls        []chatToolCall    `json:"tool_calls"`
}

type chatTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string         `json:"name"`
		Description string         `json:"description"`
		Parameters  map[string]any `json:"parameters"`
	} `json:"function"`
}

type chatBody struct {
	Messages        []chatMessage   `json:"messages"`
	Tools           []chatTool      `json:"tools"`
	ToolChoice      json.RawMessage `json:"tool_choice"`
	ReasoningEffort string          `json:"reasoning_effort"`
	Reasoning       *struct {
		Effort string `json:"effort"`
	} `json:"reasoning"`
	Temperature   *float64        `json:"temperature"`
	TopP          *float64        `json:"top_p"`
	Seed          *int64          `json:"seed"`
	Stop          json.RawMessage `json:"stop"`
	MaxTokens     *int64          `json:"max_tokens"`
	MaxCompletion *int64          `json:"max_completion_tokens"`
}

// BuildRequest translates an OpenAI Chat Completions JSON body into a stateless
// streamed Google Interactions API request body (`store: false`, `stream: true`).
func BuildRequest(chat []byte, opt Options) (Request, error) {
	var in chatBody

	decoder := json.NewDecoder(bytes.NewReader(chat))
	decoder.UseNumber()

	if err := decoder.Decode(&in); err != nil {
		return Request{}, fmt.Errorf("reading chat request: %w", err)
	}

	if strings.TrimSpace(opt.Model) == "" {
		return Request{}, errors.New("upstream model is required")
	}

	opt.Model = strings.TrimPrefix(strings.TrimSpace(opt.Model), "models/")

	names := buildSentNames(in)
	steps, systemPrompts := convertSteps(in, opt.Model, names, opt.Signatures)

	payload := object{
		"model":  opt.Model,
		"store":  false,
		"stream": true,
		"input":  steps,
	}

	if len(systemPrompts) > 0 {
		payload["system_instruction"] = strings.Join(systemPrompts, "\n\n")
	}

	tools := buildTools(in.Tools, names)
	if len(tools) > 0 {
		payload["tools"] = tools
	}

	genConfig := buildGenerationConfig(in, opt, names, len(tools) > 0)
	payload["generation_config"] = genConfig

	body, err := json.Marshal(payload)
	if err != nil {
		return Request{}, fmt.Errorf("encoding interactions request: %w", err)
	}

	return Request{Body: body, Names: names.reversed()}, nil
}

type openCall struct {
	clientID string
	id       string
	name     string
}

func convertSteps(
	in chatBody,
	model string,
	names sentNames,
	signatures func(model, callID string) string,
) (steps []object, systemPrompts []string) {
	steps = []object{}

	var open []openCall

	usedIDs := map[string]int{}

	for i, msg := range in.Messages {
		switch msg.Role {
		case "system", "developer":
			if text := strings.TrimSpace(allText(msg.Content)); text != "" {
				systemPrompts = append(systemPrompts, text)
			}
		case "user":
			if content := userContent(msg.Content); len(content) > 0 {
				steps = append(steps, object{"type": "user_input", "content": content})
			}
		case "assistant":
			steps, open = appendAssistantSteps(steps, open, usedIDs, i, msg, model, names, signatures)
		case "tool":
			answered := openCall{id: msg.ToolCallID, name: msg.Name}

			for at, call := range open {
				if msg.ToolCallID == "" || call.clientID == msg.ToolCallID {
					answered = call
					open = append(open[:at:at], open[at+1:]...)

					break
				}
			}

			if answered.name == "" {
				answered.name = "tool"
			}

			steps = append(steps, object{
				"type":     "function_result",
				"call_id":  answered.id,
				"name":     names.sent(answered.name),
				"result":   toolResultValue(msg.Content),
				"is_error": msg.IsError,
			})
		}
	}

	return steps, systemPrompts
}

func appendAssistantSteps(
	steps []object,
	open []openCall,
	usedIDs map[string]int,
	msgIndex int,
	msg chatMessage,
	model string,
	names sentNames,
	signatures func(model, callID string) string,
) ([]object, []openCall) {
	signed := false

	// Replay signed thought steps emitted by Stream in `reasoning_details`, preserving
	// order and skipping unsigned entries or entries from other formats/models
	// (omp google-interactions.ts:242-252, pi google-interactions.ts:260-272).
	for _, detail := range msg.ReasoningDetails {
		if detail.Type != "reasoning.text" || detail.Format != ReasoningDetailFormat {
			continue
		}

		if detail.Model != "" && !strings.EqualFold(detail.Model, model) {
			continue
		}

		if !IsValidThoughtSignature(detail.Signature) {
			continue
		}

		signed = true
		thoughtStep := object{
			"type":      "thought",
			"signature": detail.Signature,
		}

		if strings.TrimSpace(detail.Text) != "" {
			thoughtStep["summary"] = []object{{"type": "text", "text": detail.Text}}
		}

		steps = append(steps, thoughtStep)
	}

	// Fallback for callers that pass a message-level thought_signature directly
	// without reasoning_details.
	if !signed && IsValidThoughtSignature(msg.ThoughtSignature) {
		signed = true
		thoughtStep := object{
			"type":      "thought",
			"signature": msg.ThoughtSignature,
		}

		summary := msg.ReasoningContent
		if summary == "" {
			summary = msg.Reasoning
		}

		if strings.TrimSpace(summary) != "" {
			thoughtStep["summary"] = []object{{"type": "text", "text": summary}}
		}

		steps = append(steps, thoughtStep)
	}

	// Unpack any gaip1:<thought,thought>:<own> packed signatures carried on tool
	// calls so signed thoughts lead the turn (thought -> model_output -> function_call)
	// as 9router-go's gaipContentsToSteps does (google_ai_plan.go:353-380).
	unpackedOwn := make([]string, len(msg.ToolCalls))
	for j, call := range msg.ToolCalls {
		rawSig := call.ThoughtSignature
		if rawSig == "" && call.ExtraContent != nil && call.ExtraContent.Google != nil {
			rawSig = call.ExtraContent.Google.ThoughtSignature
		}

		if strings.HasPrefix(rawSig, packedSignaturePrefix) {
			packedThoughts, own := unpackThoughtSignature(rawSig)
			for _, t := range packedThoughts {
				signed = true
				steps = append(steps, object{
					"type":      "thought",
					"signature": t,
				})
			}

			unpackedOwn[j] = own
		}
	}

	if text := allText(msg.Content); strings.TrimSpace(text) != "" {
		steps = append(steps, object{
			"type":    "model_output",
			"content": []object{{"type": "text", "text": text}},
		})
	}

	for j, call := range msg.ToolCalls {
		name := strings.TrimSpace(call.Function.Name)
		if name == "" {
			continue
		}

		id := uniqueID(call.ID, fmt.Sprintf("call_%d_%d", msgIndex, j), usedIDs)
		open = append(open, openCall{clientID: call.ID, id: id, name: name})

		step := object{
			"type":      "function_call",
			"id":        id,
			"name":      names.sent(name),
			"arguments": parseArguments(call.Function.Arguments),
		}

		sig := unpackedOwn[j]
		if sig == "" {
			sig = resolveCallSignature(model, call, signatures, signed)
		}

		if sig != "" {
			step["signature"] = sig
			signed = true
		} else if !signed {
			// Gemini rejects function calls with no signed step ahead of them in the turn;
			// fall back to Google's sentinel (omp google-interactions.ts:256-268,
			// opencode google-interactions.ts:356-366).
			step["signature"] = SkipSignature
			signed = true
		}

		steps = append(steps, step)
	}

	return steps, open
}

func unpackThoughtSignature(sig string) (thoughts []string, own string) {
	if !strings.HasPrefix(sig, packedSignaturePrefix) {
		if IsValidThoughtSignature(sig) {
			return nil, sig
		}

		return nil, ""
	}

	thoughtList, ownPart, _ := strings.Cut(strings.TrimPrefix(sig, packedSignaturePrefix), ":")
	for _, t := range strings.Split(thoughtList, ",") {
		if t != SkipSignature && IsValidThoughtSignature(t) {
			thoughts = append(thoughts, t)
		}
	}

	if ownPart != SkipSignature && IsValidThoughtSignature(ownPart) {
		own = ownPart
	}

	return thoughts, own
}

func resolveCallSignature(
	model string, call chatToolCall, signatures func(model, callID string) string, signed bool,
) string {
	if IsValidThoughtSignature(call.ThoughtSignature) {
		return call.ThoughtSignature
	}

	if call.ExtraContent != nil && call.ExtraContent.Google != nil &&
		IsValidThoughtSignature(call.ExtraContent.Google.ThoughtSignature) {
		return call.ExtraContent.Google.ThoughtSignature
	}

	if !signed && signatures != nil && call.ID != "" {
		if cached := signatures(model, call.ID); IsValidThoughtSignature(cached) {
			return cached
		}
	}

	return ""
}

func buildTools(tools []chatTool, names sentNames) []object {
	if len(tools) == 0 {
		return nil
	}

	out := make([]object, 0, len(tools))
	for _, tool := range tools {
		name := strings.TrimSpace(tool.Function.Name)
		if name == "" {
			continue
		}

		out = append(out, object{
			"type":        "function",
			"name":        names.sent(name),
			"description": tool.Function.Description,
			"parameters":  cleanSchema(tool.Function.Parameters),
		})
	}

	return out
}

func buildGenerationConfig(in chatBody, opt Options, names sentNames, hasTools bool) object {
	cfg := object{}

	rawEffort := opt.ThinkingLevel
	if rawEffort == "" {
		rawEffort = in.ReasoningEffort
	}

	if rawEffort == "" && in.Reasoning != nil {
		rawEffort = in.Reasoning.Effort
	}

	if level := NormalizeThinkingLevel(opt.Model, rawEffort); level != "" {
		cfg["thinking_level"] = level
		if !opt.HideThinkingSummary {
			cfg["thinking_summaries"] = "auto"
		}
	}

	limit := in.MaxCompletion
	if limit == nil {
		limit = in.MaxTokens
	}

	if limit != nil && *limit > 0 {
		cfg["max_output_tokens"] = min(*limit, int64(MaxOutputTokens))
	}

	if in.Temperature != nil {
		cfg["temperature"] = *in.Temperature
	}

	if in.TopP != nil {
		cfg["top_p"] = *in.TopP
	}

	if in.Seed != nil {
		cfg["seed"] = *in.Seed
	}

	if stops := parseStopSequences(in.Stop); len(stops) > 0 {
		cfg["stop_sequences"] = stops
	}

	if hasTools {
		if choice := mapToolChoice(in.ToolChoice, names); choice != nil {
			cfg["tool_choice"] = choice
		}
	}

	return cfg
}

// NormalizeThinkingLevel maps a requested reasoning effort to the closest
// thinking_level accepted by the Interactions API for model.
// Returns "" when effort is empty or unrecognized.
//
// Per-model accepted levels (omp google-ai-ultra.kdl, pi catalog/providers/google-ai-ultra.ts):
//   - gemini-4-hydrogen, gemini-4-neon: low, medium, high, xhigh
//   - gemini-4-carbon: low, medium, high
//   - gemini-3.5-flash-lite, gemini-flash-lite-latest: minimal, low, medium, high
func NormalizeThinkingLevel(model, effort string) string {
	e := strings.ToLower(strings.TrimSpace(effort))
	switch e {
	case "minimal", "low", "medium", "high", "xhigh":
	case "max":
		e = "xhigh"
	default:
		return ""
	}

	m := strings.ToLower(strings.TrimSpace(model))
	switch m {
	case "gemini-4-hydrogen", "gemini-4-neon":
		if e == "minimal" {
			return "low"
		}

		return e
	case "gemini-4-carbon":
		if e == "minimal" {
			return "low"
		}

		if e == "xhigh" {
			return "high"
		}

		return e
	case "gemini-3.5-flash-lite", "gemini-flash-lite-latest":
		if e == "xhigh" {
			return "high"
		}

		return e
	default:
		return e
	}
}

func mapToolChoice(raw json.RawMessage, names sentNames) any {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}

	var word string
	if json.Unmarshal(raw, &word) == nil {
		switch strings.ToLower(strings.TrimSpace(word)) {
		case "auto":
			return nil
		case "none":
			return "none"
		case "required", "any":
			return "any"
		}
	}

	var named struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}

	if json.Unmarshal(raw, &named) == nil && strings.TrimSpace(named.Function.Name) != "" {
		return object{
			"allowed_tools": object{
				"mode":  "any",
				"tools": []string{names.sent(strings.TrimSpace(named.Function.Name))},
			},
		}
	}

	return nil
}

func parseStopSequences(raw json.RawMessage) []string {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}

	var single string
	if json.Unmarshal(raw, &single) == nil {
		if single != "" {
			return []string{single}
		}

		return nil
	}

	var list []string
	if json.Unmarshal(raw, &list) == nil {
		out := make([]string, 0, len(list))
		for _, s := range list {
			if s != "" {
				out = append(out, s)
			}
		}

		return out
	}

	return nil
}

func contentParts(raw json.RawMessage) (string, []map[string]json.RawMessage) {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text, nil
	}

	var parts []map[string]json.RawMessage
	_ = json.Unmarshal(raw, &parts)

	return "", parts
}

func allText(raw json.RawMessage) string {
	text, parts := contentParts(raw)
	if text != "" {
		return text
	}

	var all []string
	for _, part := range parts {
		var t string
		if json.Unmarshal(part["text"], &t) == nil && t != "" {
			all = append(all, t)
		}
	}

	return strings.Join(all, "\n")
}

func userContent(raw json.RawMessage) []object {
	text, parts := contentParts(raw)
	if text != "" {
		if strings.TrimSpace(text) == "" {
			return nil
		}

		return []object{{"type": "text", "text": text}}
	}

	var out []object

	for _, part := range parts {
		var t string
		if json.Unmarshal(part["text"], &t) == nil && strings.TrimSpace(t) != "" {
			out = append(out, object{"type": "text", "text": t})

			continue
		}

		if media, ok := extractMediaPart(part); ok {
			out = append(out, media)
		}
	}

	return out
}

// mediaKind maps a MIME type to an Interactions media kind: image, audio and
// video keep their kind; everything else becomes document (9router-go
// google_ai_plan.go:259-272).
func mediaKind(mimeType string) (kind, resolvedMime string) {
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}

	prefix, _, _ := strings.Cut(mimeType, "/")
	switch prefix {
	case "image", "audio", "video":
		return prefix, mimeType
	default:
		return "document", mimeType
	}
}

func extractMediaPart(part map[string]json.RawMessage) (object, bool) {
	if mime, data, ok := extractInlineImage(part); ok {
		kind, resolvedMime := mediaKind(mime)
		return object{"type": kind, "mime_type": resolvedMime, "data": data}, true
	}

	var pType string
	if json.Unmarshal(part["type"], &pType) != nil {
		return nil, false
	}

	switch pType {
	case "image", "audio", "video", "document", "file":
		var m, d, u string
		_ = json.Unmarshal(part["mime_type"], &m)
		_ = json.Unmarshal(part["data"], &d)
		_ = json.Unmarshal(part["uri"], &u)

		if d == "" && u == "" {
			return nil, false
		}

		kind, resolvedMime := mediaKind(m)
		out := object{"type": kind, "mime_type": resolvedMime}
		if d != "" {
			out["data"] = d
		} else {
			out["uri"] = u
		}

		return out, true
	default:
		return nil, false
	}
}

// toolResultValue returns a plain string when a tool result contains only text,
// or an array of text/image content parts when inline base64 images are present
// (omp google-interactions.ts:195-210, pi google-interactions.ts:296-308).
func toolResultValue(raw json.RawMessage) any {
	text, parts := contentParts(raw)
	if parts == nil {
		return text
	}

	var (
		texts  []string
		images []object
	)

	for _, part := range parts {
		var t string
		if json.Unmarshal(part["text"], &t) == nil && t != "" {
			texts = append(texts, t)

			continue
		}

		if mime, data, ok := extractInlineImage(part); ok {
			images = append(images, object{"type": "image", "mime_type": mime, "data": data})
		}
	}

	joined := strings.Join(texts, "\n")
	if len(images) == 0 {
		return joined
	}

	result := make([]object, 0, len(images)+1)
	if joined != "" {
		result = append(result, object{"type": "text", "text": joined})
	}

	result = append(result, images...)

	return result
}

func extractInlineImage(part map[string]json.RawMessage) (mime, data string, ok bool) {
	if raw, exists := part["image_url"]; exists {
		var imgObj struct {
			URL string `json:"url"`
		}
		if json.Unmarshal(raw, &imgObj) == nil && imgObj.URL != "" {
			if m, d, valid := parseDataURL(imgObj.URL); valid {
				return m, d, true
			}
		}

		var imgStr string
		if json.Unmarshal(raw, &imgStr) == nil && imgStr != "" {
			if m, d, valid := parseDataURL(imgStr); valid {
				return m, d, true
			}
		}
	}

	// Also accept direct {type: "image", mime_type, data} parts.
	var pType string
	if json.Unmarshal(part["type"], &pType) == nil && pType == "image" {
		var m, d string
		_ = json.Unmarshal(part["mime_type"], &m)
		_ = json.Unmarshal(part["data"], &d)

		if m != "" && d != "" {
			return m, d, true
		}
	}

	return "", "", false
}

func parseDataURL(url string) (mime, data string, ok bool) {
	rest, isData := strings.CutPrefix(url, "data:")
	if !isData {
		return "", "", false
	}

	head, data, found := strings.Cut(rest, ",")
	mime, isBase64 := strings.CutSuffix(head, ";base64")

	return mime, data, found && isBase64 && mime != "" && data != ""
}

func parseArguments(raw string) any {
	if strings.TrimSpace(raw) == "" {
		return object{}
	}

	var parsed map[string]any

	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()

	if decoder.Decode(&parsed) != nil || parsed == nil {
		return object{"params": raw}
	}

	return parsed
}

func uniqueID(id, fallback string, used map[string]int) string {
	if id == "" {
		id = fallback
	}

	used[id]++
	if n := used[id]; n > 1 {
		return id + "-" + strconv.Itoa(n)
	}

	return id
}

type sentNames map[string]string

func (n sentNames) sent(name string) string {
	if sent, ok := n[name]; ok {
		return sent
	}

	return fitName(name)
}

func (n sentNames) reversed() Names {
	out := Names{}
	for original, sent := range n {
		if original != sent {
			out[sent] = original
		}
	}

	return out
}

func buildSentNames(in chatBody) sentNames {
	var all []string

	for _, tool := range in.Tools {
		all = append(all, strings.TrimSpace(tool.Function.Name))
	}

	for _, msg := range in.Messages {
		for _, call := range msg.ToolCalls {
			all = append(all, strings.TrimSpace(call.Function.Name))
		}
	}

	names := sentNames{}
	used := map[string]bool{}

	for _, name := range all {
		if _, done := names[name]; done || name == "" {
			continue
		}

		base := fitName(name)
		sent := base

		for i := 1; used[sent]; i++ {
			suffix := "_" + strconv.Itoa(i)
			sent = base[:min(len(base), maxNameBytes-len(suffix))] + suffix
		}

		names[name] = sent
		used[sent] = true
	}

	return names
}

func fitName(name string) string {
	fitted := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			return r
		}

		return '_'
	}, name)

	if fitted == "" || (fitted[0] >= '0' && fitted[0] <= '9') || fitted[0] == '-' {
		fitted = "_" + fitted
	}

	return fitted[:min(len(fitted), maxNameBytes)]
}
