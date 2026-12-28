package orchestration

import (
	"context"
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// recordedQuery keeps the statement and arguments of the query it is given and runs nothing.
type recordedQuery struct {
	store.DBTX

	query string
	args  []any
}

func (r *recordedQuery) QueryContext(_ context.Context, query string, args ...any) (*sql.Rows, error) {
	r.query, r.args = query, args

	return nil, context.Canceled
}

// A Channel's messages are looked up by their ids, not by reading what the chat was given over its whole life.
func TestChannelMessagesGivenReadsTheirIDs(t *testing.T) {
	t.Parallel()

	db := openMigrated(t)

	var q recordedQuery

	_, err := store.New(&q).ChannelMessagesGiven(t.Context(), store.ChannelMessagesGivenParams{
		ChatID: "c", MessageIds: []sql.NullString{{String: "a", Valid: true}, {String: "b", Valid: true}},
	})
	require.ErrorIs(t, err, context.Canceled)

	assert.Contains(t, queryPlan(t.Context(), t, db, q.query, q.args...),
		"chat_messages_channel_message (chat_id=? AND channel_message_id=?")
}
