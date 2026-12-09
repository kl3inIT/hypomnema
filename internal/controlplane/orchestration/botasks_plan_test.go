package orchestration

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// Scenario (issue #2454): the notice an ask leaves in the asked Bot's main chat is found by the Bot and the notice's
// seq, in the index made for it, both when a chat's messages are listed and when its stream looks for the asks.
func TestTheNoticeOfAnAskIsFoundByItsIndex(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openMigrated(t)

	recorder := &queryRecorder{DB: db}
	q := store.New(recorder)

	_, err := q.ListChatMessages(ctx, store.ListChatMessagesParams{ChatID: "cht_1", Before: 100, Lim: 50})
	require.NoError(t, err)
	plan := queryPlan(ctx, t, db, recorder.query, recorder.args...)
	assert.Contains(t, plan, "bot_asks_to_bot (to_bot=? AND notice_seq=?)")

	_, err = q.ListChatBotAskLines(ctx, "cht_1")
	require.NoError(t, err)
	plan = queryPlan(ctx, t, db, recorder.query, recorder.args...)
	assert.Contains(t, plan, "bot_asks_to_bot (to_bot=?")
}
