package orchestration

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// Scenario: issue #2921. Whether a Bot was used since its change is asked every 10 seconds while the chat of the
// change is open, and read every message of the Bot's chats. It reads only the Bot replies since the change.
func TestBotRepliedSinceReadsOnlyTheRepliesSince(t *testing.T) {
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
			_, err := store.New(recorder).BotRepliedSince(ctx, store.BotRepliedSinceParams{
				Bot: "coordinator", Since: 1, ChatID: "cht_y",
			})
			require.NoError(t, err)

			plan := queryPlan(ctx, t, db, recorder.query, recorder.args...)
			// The replies are the outer loop: inside one over the chats, they would be read once for each chat.
			assert.Regexp(t, `(?s)SEARCH m USING COVERING INDEX chat_messages_reply \(created_at>\?\).*(SEARCH|SCAN) c\b`, plan)
		})
	}
}

// Scenario: issue #2921. A use is a reply of the Bot at or after the moment, in a chat of the Bot other than the one
// left out, among thousands of its older messages and newer ones that are no reply.
func TestBotRepliedSince(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openMigrated(t)

	seedLargeChatHistory(t, db, "cht_big", 500) // its replies are at 3 to 1001

	for _, chat := range [][]any{{"cht_change", "coordinator"}, {"cht_other_bot", "bot_other"}} {
		_, err := db.ExecContext(ctx, `INSERT INTO chats (id, title, bot_id, created_at, updated_at)
			VALUES (?, 'c', ?, 1, 1)`, chat...)
		require.NoError(t, err)
	}

	for _, m := range [][]any{
		{"cht_change", "coordinator", 3000},
		{"cht_other_bot", "coordinator", 3000},
		{"cht_big", "owner", 3000},
		{"cht_big", "tool", 3000},
		{"cht_big", "system", 3000},
	} {
		_, err := db.ExecContext(ctx, `INSERT INTO chat_messages (chat_id, role, text, created_at)
			VALUES (?, ?, 'x', ?)`, m...)
		require.NoError(t, err)
	}

	q := store.New(db)

	for _, c := range []struct {
		name, bot, chat string
		since, want     int64
	}{
		{"a reply at the moment", "coordinator", "cht_change", 1001, 1},
		{"none since", "coordinator", "cht_change", 1002, 0},
		{"one only in the chat left out", "coordinator", "cht_change", 2000, 0},
		{"that chat counted", "coordinator", "cht_big", 2000, 1},
		{"another Bot's", "bot_other", "cht_change", 2000, 1},
		{"a Bot with no chat", "bot_none", "cht_change", 0, 0},
	} {
		got, err := q.BotRepliedSince(ctx, store.BotRepliedSinceParams{Bot: c.bot, Since: c.since, ChatID: c.chat})
		require.NoError(t, err)
		assert.Equal(t, c.want, got, c.name)
	}
}
