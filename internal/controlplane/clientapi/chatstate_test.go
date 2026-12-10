package clientapi

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario (issue #2452): the owner reloads a chat's page while its Bot works. The stream opens with pi working and
// the start of its turn, so that the page counts "Working for" from that start rather than from the reload. An idle
// chat's stream opens with no start (TestStreamChatShowsPiLive).
func TestAChatsStreamOpensWithTheStartOfTheTurnPiWorksOn(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	chat, err := w.svc.CreateChat(ctx, "", "")
	require.NoError(t, err)

	started := time.Date(2026, 12, 9, 10, 15, 30, 0, time.UTC)
	w.pi.since.Store(started)
	w.pi.working.Store(chat.ID)

	working := streamOf(t, w, chat.ID).next()
	require.Equal(t, "state", working.event)

	var state struct {
		Working   bool       `json:"working"`
		StartedAt *time.Time `json:"started_at"`
	}

	require.NoError(t, json.Unmarshal([]byte(working.data), &state))
	assert.True(t, state.Working)
	require.NotNil(t, state.StartedAt, "a working chat's stream says when the turn started: %s", working.data)
	assert.True(t, started.Equal(*state.StartedAt), "the turn's start, not the stream's: %s", working.data)
}
