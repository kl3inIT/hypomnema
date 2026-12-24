package orchestration

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// Scenario: issue #2921. The routine and channel marks of a chat that has neither were decided by reading all of its
// messages, on each load of the sidebar. Each look reads only its partial index, whose condition is made of the
// query's own terms.
func TestChatMarksReadTheirIndexes(t *testing.T) {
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
			q := store.New(recorder)

			_, err := q.GetChatMarks(ctx, "cht_x")
			require.NoError(t, err)

			plan := queryPlan(ctx, t, db, recorder.query, recorder.args...)
			assert.Contains(t, plan, "chat_messages_routine_wake (chat_id=?)", plan)
			assert.Contains(t, plan, "chat_messages_sender (chat_id=?)", plan)

			_, err = q.ListChats(ctx, store.ListChatsParams{Lim: 50})
			require.NoError(t, err)

			plan = queryPlan(ctx, t, db, recorder.query, recorder.args...)
			// The routine look is made twice: for a row's mark, and for the chat a Bot with no main chat opens.
			assert.Equal(t, 2, strings.Count(plan, "chat_messages_routine_wake (chat_id=?)"), plan)
			assert.Contains(t, plan, "chat_messages_sender (chat_id=?)", plan)
		})
	}
}

// Scenario: issue #2921. The indexes change how the marks of a big chat are found, not which they are: with one
// message of each kind among thousands that mark nothing, or one that only looks like a mark.
func TestChatMarksOfBigChats(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openMigrated(t)

	type message struct {
		role, kind, text string
		event, sender    any
		toCoordinator    int
	}

	cases := []struct {
		id, title        string
		extra            message
		routine, channel int64
	}{
		{id: "cht_plain", title: "c"},
		{id: "cht_routine", title: "c", routine: 1,
			extra: message{role: "system", kind: "wake", text: "Routine triage", toCoordinator: 1}},
		// LIKE takes no note of case.
		{id: "cht_lower", title: "c", routine: 1,
			extra: message{role: "system", kind: "wake", text: "routine triage", toCoordinator: 1}},
		{id: "cht_other_wake", title: "c",
			extra: message{role: "system", kind: "wake", text: "Background command ended", toCoordinator: 1}},
		{id: "cht_event_wake", title: "c",
			extra: message{role: "system", kind: "wake", text: "Routine triage", event: 1, toCoordinator: 1}},
		{id: "cht_not_to_pi", title: "c",
			extra: message{role: "system", kind: "wake", text: "Routine triage"}},
		{id: "cht_said", title: "c", extra: message{role: "owner", text: "Routine triage"}},
		{id: "cht_sender", title: "c", channel: 1, extra: message{role: "owner", text: "hi", sender: "ou_1"}},
		{id: "cht_reply_sender", title: "c", extra: message{role: "coordinator", text: "hi", sender: "ou_1"}},
		{id: "cht_lark", title: "Lark: An", channel: 1,
			extra: message{role: "owner", text: "[Lark message from An, who is not the owner. x] hi"}},
		{id: "cht_lark_owner", title: "Lark: An", extra: message{role: "owner", text: "hi"}},
	}

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)

	insert := func(chat string, m message) {
		_, err := tx.ExecContext(ctx, `INSERT INTO chat_messages (chat_id, role, kind, text, event_seq, sender_id,
			to_coordinator, delivered_at, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, NULL, 1)`,
			chat, m.role, m.kind, m.text, m.event, m.sender, m.toCoordinator)
		require.NoError(t, err)
	}

	_, err = tx.ExecContext(ctx, `INSERT INTO events (seq, kind, payload, created_at)
		VALUES (1, 'run.created', '{}', 1)`)
	require.NoError(t, err)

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
	}

	require.NoError(t, tx.Commit())

	q := store.New(db)
	rows, err := q.ListChats(ctx, store.ListChatsParams{Lim: 50})
	require.NoError(t, err)

	listed := map[string]store.ListChatsRow{}
	for _, r := range rows {
		listed[r.Chat.ID] = r
	}

	for _, c := range cases {
		marks, err := q.GetChatMarks(ctx, c.id)
		require.NoError(t, err)
		assert.Equal(t, []int64{c.routine, c.channel}, []int64{marks.Routine, marks.Channel}, c.id)
		assert.Equal(t, []int64{c.routine, c.channel}, []int64{listed[c.id].Routine, listed[c.id].Channel}, c.id)
		assert.Equal(t, "filler", listed[c.id].LastText, c.id)
	}
}
