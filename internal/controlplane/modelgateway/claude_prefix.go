package modelgateway

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"sync"
	"time"
)

// claudePrefixTTL matches Claude's 1-hour warm cache window (subscription/rank.go claudeWarm).
const claudePrefixTTL = time.Hour

type claudePrefixKey struct {
	keyID     string
	accountID string
}

type claudePrefixEntry struct {
	hashes [][32]byte
	seen   time.Time
}

// claudePrefixes keeps per-message SHA-256 hashes (never text) of the previous Claude chat request for each
// (key, account) within claudePrefixTTL, so gateway_usage can record where a prompt prefix diverged (issue #2549).
type claudePrefixes struct {
	mu      sync.Mutex
	entries map[claudePrefixKey]claudePrefixEntry
}

func newClaudePrefixes() *claudePrefixes {
	return &claudePrefixes{entries: map[claudePrefixKey]claudePrefixEntry{}}
}

// observe hashes rawMessages, compares them against the previous request for (keyID, accountID) within
// claudePrefixTTL, updates the stored hashes, and returns the 0-based index of the first differing message
// (nil when there is no prior live entry or when the shared prefix is identical) along with the message count.
func (p *claudePrefixes) observe(
	keyID, accountID string, rawMessages json.RawMessage, now time.Time,
) (divergedAt *int64, count int64, ok bool) {
	if p == nil || keyID == "" || accountID == "" {
		return nil, 0, false
	}

	hashes, ok := hashChatMessages(rawMessages)
	if !ok {
		return nil, 0, false
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	for k, e := range p.entries {
		if now.Sub(e.seen) >= claudePrefixTTL {
			delete(p.entries, k)
		}
	}

	key := claudePrefixKey{keyID: keyID, accountID: accountID}
	if prev, found := p.entries[key]; found {
		n := min(len(prev.hashes), len(hashes))
		for i := range n {
			if prev.hashes[i] != hashes[i] {
				idx := int64(i)
				divergedAt = &idx

				break
			}
		}
	}

	p.entries[key] = claudePrefixEntry{hashes: hashes, seen: now}

	return divergedAt, int64(len(hashes)), true
}

func hashChatMessages(raw json.RawMessage) ([][32]byte, bool) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, false
	}

	var msgs []json.RawMessage
	if err := json.Unmarshal(raw, &msgs); err != nil || len(msgs) == 0 {
		return nil, false
	}

	hashes := make([][32]byte, len(msgs))
	for i, m := range msgs {
		hashes[i] = hashChatMessage(m)
	}

	return hashes, true
}

func hashChatMessage(raw json.RawMessage) [32]byte {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	var v any
	if err := dec.Decode(&v); err != nil {
		return sha256.Sum256(bytes.TrimSpace(raw))
	}

	stripCacheControl(v)

	canonical, err := json.Marshal(v)
	if err != nil {
		return sha256.Sum256(bytes.TrimSpace(raw))
	}

	return sha256.Sum256(canonical)
}

// stripCacheControl removes cache_control markers before hashing so moving a breakpoint between turns does not report
// a false prefix divergence.
func stripCacheControl(v any) {
	switch x := v.(type) {
	case map[string]any:
		delete(x, "cache_control")
		for _, child := range x {
			stripCacheControl(child)
		}
	case []any:
		for _, elem := range x {
			stripCacheControl(elem)
		}
	}
}
