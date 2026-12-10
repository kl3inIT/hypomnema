package modelgateway

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario (issue #2547): the next turn of a conversation carries the digests of the turn before as its own first
// ones, whatever cache_control markers moved; another conversation, or other tools, share none. A digest is 64 hex
// characters, never the prompt's text.
func TestPrefixDigestsFollowAConversation(t *testing.T) {
	t.Parallel()

	turn1 := prefixDigests([]byte(`{"model":"opus","tools":[{"name":"read"}],"messages":[
		{"role":"system","content":"You are the Bot."},
		{"role":"user","content":[{"type":"text","text":"hello","cache_control":{"type":"ephemeral"}}]}]}`))
	turn2 := prefixDigests([]byte(`{"model":"opus","tools":[{"name":"read"}],"messages":[
		{"role":"system","content":"You are the Bot."},
		{"content":[{"text":"hello","type":"text"}],"role":"user"},
		{"role":"assistant","content":"hi"},
		{"role":"user","content":[{"type":"text","text":"more","cache_control":{"type":"ephemeral","ttl":"1h"}}]}]}`))
	other := prefixDigests([]byte(`{"model":"opus","tools":[{"name":"read"}],"messages":[
		{"role":"system","content":"You are the Bot."},
		{"role":"user","content":[{"type":"text","text":"goodbye"}]}]}`))
	otherTools := prefixDigests([]byte(`{"model":"opus","tools":[{"name":"write"}],"messages":[
		{"role":"system","content":"You are the Bot."},
		{"role":"user","content":[{"type":"text","text":"hello"}]}]}`))

	require.Len(t, turn1, 2)
	require.Len(t, turn2, 4)
	assert.Equal(t, turn1, turn2[:2], "the next turn starts with the turn before")
	assert.Equal(t, turn1[0], other[0], "the same system prompt")
	assert.NotEqual(t, turn1[1], other[1], "another conversation")
	assert.NotEqual(t, turn1[0], otherTools[0], "other tools")

	for _, d := range turn2 {
		assert.Regexp(t, `^[0-9a-f]{64}$`, d)
	}

	assert.Empty(t, prefixDigests([]byte(`{"model":"opus"}`)))
	assert.Empty(t, prefixDigests([]byte(`not json`)))
}

// Scenario (issue #2547): a Messages request's system prompt is part of its prefix.
func TestPrefixDigestsReadAMessagesSystemPrompt(t *testing.T) {
	t.Parallel()

	a := prefixDigests([]byte(`{"system":[{"type":"text","text":"A"}],"messages":[{"role":"user","content":"x"}]}`))
	b := prefixDigests([]byte(`{"system":[{"type":"text","text":"B"}],"messages":[{"role":"user","content":"x"}]}`))

	require.Len(t, a, 1)
	assert.NotEqual(t, a, b)
}
