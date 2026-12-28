package agentapi_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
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

// Scenario (issue #3023, row 10): a prompt Routine's run ends waiting for the owner's word. Its wait opens and is
// pushed once, though what a run only found is proposed; the Bot drops it from the run.
func TestARoutinesRunSaysItWaitsForTheOwnersWord(t *testing.T) {
	t.Parallel()

	w := newWorldAt(t, newHeldClock(time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)))
	ctx := t.Context()

	bot, err := w.svc.PutBot(ctx, orchestration.Bot{Name: "beyondpilot"})
	require.NoError(t, err)

	_, _, err = w.svc.AddToken(ctx, "pi", bearertoken.Coordinator)
	require.NoError(t, err)

	routine, err := w.svc.Routines().PutRoutine(ctx, routinestore.RoutineSpec{
		Bot: bot.ID, Name: "merge-ready", Kind: routinestore.RoutinePrompt, Prompt: "Merge ready pull requests.",
		EveryMinutes: 60,
	}, routinestore.RoutineAuthor{})
	require.NoError(t, err)

	run, err := w.svc.RunRoutineNow(ctx, routine.ID)
	require.NoError(t, err)

	pi, err := w.svc.AddBotToken(ctx, "pi", run.Run.ChatID, bot.ID)
	require.NoError(t, err)

	item := w.inbox(pi, agenttool.ToolInboxAdd, map[string]any{
		"title": "Say when your demo is over",
		"waits": map[string]any{"key": "demo-over", "holds": []string{"https://github.com/kl3inIT/BeyondPilot/pull/1676"}},
	})
	assert.Equal(t, inboxstore.Open, item.State)
	assert.Equal(t, inboxstore.FromRoutine, item.Source.Kind)
	assert.Equal(t, []string{item.ID}, w.inboxList(pi, map[string]any{"needs_you": true}))

	pushes, err := w.svc.QueuedPushes(ctx, 10)
	require.NoError(t, err)
	require.Len(t, pushes, 1)
	assert.Equal(t, "beyondpilot waits for you", pushes[0].Title)
	assert.Equal(t, "/chats/"+run.Run.ChatID, pushes[0].Path)

	_, text, failed := w.use(pi, agenttool.ToolInboxAdd, `{"title":"Merge the rest","state":"open"}`)
	assert.True(t, failed, "a run opens no item it only found: %s", text)

	dropped := w.inbox(pi, agenttool.ToolInboxDrop, map[string]any{"id": item.ID, "reason": "No longer needed."})
	assert.Equal(t, "dropped", dropped.State)
}
