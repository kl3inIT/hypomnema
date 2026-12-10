package modelgateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// The digests of a conversation's prefix, by which a Claude request whose session has no pin finds the account
// that served its conversation (issue #2547; subscription/pins.go). As LiteLLM's prompt-caching pins
// (litellm/router_utils/prompt_caching_cache.py _positions_of, _chain_digest), each digest chains SHA-256 over the
// tools, the system prompt and every message up to its own, with the cache_control markers left out, so a marker
// that moved forward since the last turn does not change the digests of what came before. Only the digests leave
// this file; the prompt is not kept.

type conversationPrefixKey struct{}

// withConversationPrefix gives the request of ctx the digests of the conversation a Claude body carries (a chat
// completions or a Messages request).
func withConversationPrefix(ctx context.Context, body []byte) context.Context {
	digests := prefixDigests(body)
	if len(digests) == 0 {
		return ctx
	}

	return context.WithValue(ctx, conversationPrefixKey{}, digests)
}

// ConversationPrefix is the digests of the conversation the request of ctx carries, one a message, oldest first.
func ConversationPrefix(ctx context.Context) []string {
	digests, _ := ctx.Value(conversationPrefixKey{}).([]string)

	return digests
}

// prefixDigests is the chained digest of each message of a body's conversation, oldest first; none for a body
// that is not a JSON object with messages.
func prefixDigests(body []byte) []string {
	var req struct {
		Tools    json.RawMessage   `json:"tools"`
		System   json.RawMessage   `json:"system"`
		Messages []json.RawMessage `json:"messages"`
	}

	if json.Unmarshal(body, &req) != nil || len(req.Messages) == 0 {
		return nil
	}

	digest := sha256.Sum256(canonicalUnit(req.Tools))
	chain := func(unit json.RawMessage) {
		digest = sha256.Sum256(append(digest[:], canonicalUnit(unit)...))
	}

	if len(req.System) > 0 {
		chain(req.System)
	}

	out := make([]string, 0, len(req.Messages))

	for _, m := range req.Messages {
		chain(m)
		out = append(out, hex.EncodeToString(digest[:]))
	}

	return out
}

// canonicalUnit is a JSON value with its object keys sorted and every cache_control left out; a value that does not
// decode is taken as it is.
func canonicalUnit(raw json.RawMessage) []byte {
	if len(raw) == 0 {
		return nil
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	var v any
	if dec.Decode(&v) != nil {
		return raw
	}

	out, err := json.Marshal(withoutCacheControl(v))
	if err != nil {
		return raw
	}

	return out
}

func withoutCacheControl(v any) any {
	switch t := v.(type) {
	case map[string]any:
		delete(t, "cache_control")

		for k, e := range t {
			t[k] = withoutCacheControl(e)
		}
	case []any:
		for i, e := range t {
			t[i] = withoutCacheControl(e)
		}
	}

	return v
}
