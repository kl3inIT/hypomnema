package orchestration

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// Scenario: issue #2921. The chats a Bot's recall and chat_search read were found by reading all messages of its
// chats, before an owner's message reached it. The marks read the partial indexes GetChatMarks reads.
func TestOwnerChatsOfBotReadTheMarkIndexes(t *testing.T) {
	t.Parallel()

	for _, analyze := range []bool{false, true} {
		t.Run(fmt.Sprintf("analyzed=%t", analyze), func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			db := openMigrated(t)
			seedLargeChatHistory(t, db, "cht_x", 500)

			if analyze {
				_, err := db.ExecContext(ctx, `ANALYZE`)
				require.NoError(t, err)
			}

			recorder := &queryRecorder{DB: db}
			_, err := store.New(recorder).ListOwnerChatsOfBot(ctx, "coordinator")
			require.NoError(t, err)

			plan := queryPlan(ctx, t, db, recorder.query, recorder.args...)
			assert.Contains(t, plan, "chat_messages_routine_wake (chat_id=?)", plan)
			assert.Contains(t, plan, "chat_messages_sender (chat_id=?)", plan)
			assert.NotContains(t, plan, "sqlite_autoindex_chat_messages_1", plan)
		})
	}
}

// Scenario: issue #2921. Among thousands of messages that mark nothing, each mark still takes a chat out of its
// Bot's search, and a message that only looks like one does not.
func TestOwnerChatsOfBotWithBigChats(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openMigrated(t)

	_, err := db.ExecContext(ctx, `INSERT INTO events (seq, kind, payload, created_at)
		VALUES (1, 'run.created', '{}', 1)`)
	require.NoError(t, err)

	type message struct {
		role, kind, text string
		event, sender    any
		toCoordinator    int
	}

	cases := []struct {
		id, title string
		extra     message
		found     bool
	}{
		{id: "cht_plain", title: "c", found: true},
		{id: "cht_routine", title: "c",
			extra: message{role: "system", kind: "wake", text: "Routine triage", toCoordinator: 1}},
		{id: "cht_lower", title: "c",
			extra: message{role: "system", kind: "wake", text: "routine triage", toCoordinator: 1}},
		{id: "cht_other_wake", title: "c", found: true,
			extra: message{role: "system", kind: "wake", text: "Background command ended", toCoordinator: 1}},
		{id: "cht_event_wake", title: "c", found: true,
			extra: message{role: "system", kind: "wake", text: "Routine triage", event: 1, toCoordinator: 1}},
		{id: "cht_not_to_pi", title: "c", found: true,
			extra: message{role: "system", kind: "wake", text: "Routine triage"}},
		{id: "cht_sender", title: "c", extra: message{role: "owner", text: "hi", sender: "ou_1"}},
		{id: "cht_reply_sender", title: "c", found: true,
			extra: message{role: "coordinator", text: "hi", sender: "ou_1"}},
		{id: "cht_lark", title: "Lark: An",
			extra: message{role: "owner", text: "[Lark message from An, who is not the owner. x] hi"}},
		{id: "cht_lark_owner", title: "Lark: An", found: true, extra: message{role: "owner", text: "hi"}},
	}

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)

	insert := func(chat string, m message) {
		_, err := tx.ExecContext(ctx, `INSERT INTO chat_messages (chat_id, role, kind, text, event_seq, sender_id,
			to_coordinator, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, 1)`,
			chat, m.role, m.kind, m.text, m.event, m.sender, m.toCoordinator)
		require.NoError(t, err)
	}

	var want []string

	for _, c := range cases {
		_, err := tx.ExecContext(ctx, `INSERT INTO chats (id, title, created_at, updated_at) VALUES (?, ?, 1, 1)`,
			c.id, c.title)
		require.NoError(t, err)

		if c.extra.role != "" {
			insert(c.id, c.extra)
		}

		for range 1000 {
			insert(c.id, message{role: "owner", text: "filler"})
			insert(c.id, message{role: "tool", text: "filler"})
		}

		if c.found {
			want = append(want, c.id)
		}
	}

	require.NoError(t, tx.Commit())

	rows, err := store.New(db).ListOwnerChatsOfBot(ctx, "coordinator")
	require.NoError(t, err)

	var got []string
	for _, r := range rows {
		got = append(got, r.ID)
	}

	assert.ElementsMatch(t, want, got)
}
