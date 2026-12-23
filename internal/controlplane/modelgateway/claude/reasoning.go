package claude

import (
	"encoding/json"
	"strings"
)

// Claude's signed thinking over the chat route (issue #2528). A thinking block travels to a chat client as
// OpenRouter's reasoning_details entries (a `reasoning.text` entry with its text and signature, a
// `reasoning.encrypted` one with a redacted block's data), which pi keeps and sends back on the assistant message
// (pi-ai api/openai-completions.js:99-116, 976-982). The entries on an assistant message become those blocks again,
// in order, before the turn's text and tool calls; one Claude could not verify is left out, as LiteLLM replays only
// signed blocks (_replayable_thinking_blocks, litellm_core_utils/prompt_templates/factory.py:3331).

// ReasoningFormat is OpenRouter's format name for an entry holding an Anthropic thinking block.
const ReasoningFormat = "anthropic-claude-v1"

// reasoningDetail is one reasoning_details entry. Model is the model that produced the block: a block is replayed
// only to that model, so a fallback back to Claude sends only its own blocks (#2528 row 2; the claude-api skill's
// preserved-thinking-migration/causes.md, "Switching models mid-conversation").
type reasoningDetail struct {
	Type      string  `json:"type"`
	Text      *string `json:"text,omitempty"`
	Signature string  `json:"signature,omitempty"`
	Data      string  `json:"data,omitempty"`
	Format    string  `json:"format"`
	Model     string  `json:"model,omitempty"`
	Index     int     `json:"index"`
}

// replayedReasoning turns an assistant message's reasoning_details back into the thinking and redacted_thinking
// blocks model produced, in their order. An entry without a signature or data, in another format, or of another
// model is dropped: Claude would refuse or ignore it.
func replayedReasoning(raw json.RawMessage, model string) []any {
	blocks := []any{}

	var details []reasoningDetail
	if len(raw) == 0 || json.Unmarshal(raw, &details) != nil {
		return blocks
	}

	for _, d := range details {
		if d.Format != ReasoningFormat || !sameModel(d.Model, model) {
			continue
		}

		switch d.Type {
		case "reasoning.text":
			if d.Signature == "" {
				continue
			}

			text := ""
			if d.Text != nil {
				text = *d.Text
			}

			blocks = append(blocks, item{"type": "thinking", "thinking": text, "signature": d.Signature})
		case "reasoning.encrypted":
			if d.Data != "" {
				blocks = append(blocks, item{"type": "redacted_thinking", "data": d.Data})
			}
		}
	}

	return blocks
}

// sameModel says whether blocks of the entry's model are the request model's own. Claude answers an alias
// (claude-haiku-4-5) with the snapshot it resolved to (claude-haiku-4-5-20251001), whose blocks are the alias's;
// two snapshots of different dates are different models.
func sameModel(entry, model string) bool {
	if entry == "" {
		return false
	}

	if entry == model {
		return true
	}

	entryBase, entryDated := withoutSnapshotDate(entry)
	modelBase, modelDated := withoutSnapshotDate(model)

	return entryDated != modelDated && entryBase == modelBase
}

// withoutSnapshotDate names a Claude model without its snapshot's date, and says whether it had one.
func withoutSnapshotDate(model string) (string, bool) {
	n := len(model) - len("-20251001")
	if n <= 0 || model[n] != '-' || strings.Trim(model[n+1:], "0123456789") != "" {
		return model, false
	}

	return model[:n], true
}

// WithoutClaudeReasoning removes the Claude entries from the reasoning_details of a chat request's messages, for a
// model of another vendor (#2528 row 2). It reports false, with messages as they were, when none was there.
func WithoutClaudeReasoning(messages json.RawMessage) (json.RawMessage, bool) {
	if !strings.Contains(string(messages), ReasoningFormat) {
		return messages, false
	}

	var list []map[string]json.RawMessage
	if json.Unmarshal(messages, &list) != nil {
		return messages, false
	}

	changed := false

	for _, msg := range list {
		raw, ok := msg["reasoning_details"]
		if !ok {
			continue
		}

		var details []json.RawMessage
		if json.Unmarshal(raw, &details) != nil {
			continue
		}

		kept := details[:0]

		for _, d := range details {
			var head struct {
				Format string `json:"format"`
			}

			if json.Unmarshal(d, &head) == nil && head.Format == ReasoningFormat {
				changed = true

				continue
			}

			kept = append(kept, d)
		}

		if len(kept) == len(details) {
			continue
		}

		if len(kept) == 0 {
			delete(msg, "reasoning_details")

			continue
		}

		if msg["reasoning_details"], ok = marshalRaw(kept); !ok {
			return messages, false
		}
	}

	if !changed {
		return messages, false
	}

	out, ok := marshalRaw(list)
	if !ok {
		return messages, false
	}

	return out, true
}

func marshalRaw(v any) (json.RawMessage, bool) {
	out, err := json.Marshal(v)

	return out, err == nil
}

// applyBlockBinding forwards the caller's thinking.block_binding unchanged (#2528 row 3; causes.md, "A library,
// proxy or gateway that rewrites what it forwards"). A model that thinks without being asked to gets the adaptive
// thinking it runs anyway; on any other the field has no thinking to bind and is left out.
func applyBlockBinding(body item, model string, binding json.RawMessage) {
	if len(binding) == 0 || string(binding) == "null" {
		return
	}

	thinking, ok := body["thinking"].(item)
	if !ok {
		if !modelUsesProgressDisplay(model) {
			return
		}

		thinking = item{"type": "adaptive"}
	}

	thinking["block_binding"] = binding
	body["thinking"] = thinking
}

// defaultBlockBinding asks Opus 5.6 and Sonnet 5.6 to drop the thinking blocks bound to a prefix that has changed,
// where the API's own default is a 400 (issue #2890; Anthropic, preserved thinking, prefix checks). pi asks the same
// for every request to them (pi-ai 1.11.0 anthropic-messages.js:1108-1115). A caller's own value stays; so does
// thinking that is not adaptive, which takes no block_binding. BuildWire adds the beta from the body.
func defaultBlockBinding(body item, model string) {
	if !isClaude56Model(model) {
		return
	}

	thinking, ok := body["thinking"].(item)
	if !ok {
		if body["thinking"] != nil {
			return
		}

		thinking = item{"type": "adaptive"}
	}

	if stringAt(thinking, "type") != "adaptive" || !unset(thinking["block_binding"]) {
		return
	}

	thinking["block_binding"] = item{"prefix_mismatch_behavior": "drop_block"}
	body["thinking"] = thinking
}

// unset reports whether a field is missing or null.
func unset(v any) bool {
	raw, isRaw := v.(json.RawMessage)

	return v == nil || isRaw && (len(raw) == 0 || string(raw) == "null")
}

// countDropped counts the thinking_dropped entries of an answer's input_transformations.
func countDropped(transformations json.RawMessage) int64 {
	var list []struct {
		Type string `json:"type"`
	}

	if json.Unmarshal(transformations, &list) != nil {
		return 0
	}

	var n int64

	for _, t := range list {
		if t.Type == "thinking_dropped" {
			n++
		}
	}

	return n
}
