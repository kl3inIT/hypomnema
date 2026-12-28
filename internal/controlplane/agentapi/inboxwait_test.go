package agentapi_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// Scenario (issue #3023, row 10): a Bot told to hold merges adds what it waits for with inbox_add waits: an open item
// of the owner's that needs him, pushed once. A later wake-up adds it again and changes the same item; the Bot drops
// it without quoting him once it waits no more.
func TestABotSaysItWaitsForTheOwnersWord(t *testing.T) {
	t.Parallel()

	w := newWorldAt(t, newHeldClock(time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)))
	ctx := t.Context()

	bot, err := w.svc.PutBot(ctx, orchestration.Bot{Name: "beyondpilot"})
	require.NoError(t, err)

	pi, chat := w.inboxPi(bot)
	pr := "https://github.com/kl3inIT/BeyondPilot/pull/1676"
	add := map[string]any{
		"title": "Say when your demo is over", "notes": "I hold the merges until you say so.",
		"waits": map[string]any{"key": "demo-over", "holds": []string{pr}},
	}

	item := w.inbox(pi, agenttool.ToolInboxAdd, add)
	assert.Equal(t, "open", item.State)
	assert.Equal(t, []string{item.ID}, w.inboxList(pi, map[string]any{"needs_you": true}))

	stored, err := w.svc.Inbox().Get(ctx, item.ID)
	require.NoError(t, err)
	require.NotNil(t, stored.Wait)
	assert.Equal(t, chat, stored.Wait.Chat)
	assert.Equal(t, []string{pr}, stored.Wait.Holds)

	pushes, err := w.svc.QueuedPushes(ctx, 10)
	require.NoError(t, err)
	require.Len(t, pushes, 1)
	assert.Equal(t, "beyondpilot waits for you", pushes[0].Title)
	assert.Equal(t, "Say when your demo is over\nI hold the merges until you say so.", pushes[0].Body)
	assert.Equal(t, "/chats/"+chat, pushes[0].Path)
	require.NoError(t, w.svc.PushSent(ctx, pushes[0].Seq))

	again := w.inbox(pi, agenttool.ToolInboxAdd, add)
	assert.Equal(t, item.ID, again.ID)
	pushes, err = w.svc.QueuedPushes(ctx, 10)
	require.NoError(t, err)
	assert.Empty(t, pushes)

	for name, extra := range map[string]map[string]any{
		"another's":      {"assignee_kind": "person", "assignee": "Lan"},
		"a draft":        {"draft": "Done."},
		"a proposal":     {"state": "proposed"},
		"an address":     {"waits": map[string]any{"key": "x", "holds": []string{"#1676"}}},
		"without a name": {"waits": map[string]any{}},
	} {
		args := map[string]any{"title": "Say which logo", "waits": map[string]any{"key": "logo"}}
		for k, v := range extra {
			args[k] = v
		}

		raw, err := json.Marshal(args)
		require.NoError(t, err)
		status, text, isError := w.use(pi, agenttool.ToolInboxAdd, string(raw))
		require.Equal(t, http.StatusOK, status, text)
		assert.True(t, isError, "%s: %s", name, text)
	}

	dropped := w.inbox(pi, agenttool.ToolInboxDrop, map[string]any{"id": item.ID, "reason": "He said it is over."})
	assert.Equal(t, "dropped", dropped.State)
	assert.Empty(t, w.inboxList(pi, map[string]any{"needs_you": true}))
}
