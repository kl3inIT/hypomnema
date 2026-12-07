package inboxstore_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/storeerr"
)

// Scenario (issue #1890, Z3): TellRoutineDelivery creates one open owner Inbox item per Routine run, linking to the
// Routine's chat when it has one and falling back to FromRoutine otherwise; calling it again for the same run—even
// after the owner closes the item—returns the existing item unchanged, and it never fires the onCreated hook.
func TestTellRoutineDeliveryIsIdempotentPerRun(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	emitted := 0
	w.inbox.WithOnCreated(func(context.Context, inboxstore.Todo) { emitted++ })

	first, added, err := w.inbox.TellRoutineDelivery(ctx, inboxstore.DeliveryNotice{
		RunID:  "rrn_1",
		ChatID: w.chat,
		Title:  `Routine "daily-stats" delivery failed`,
		Notes:  "Routine \"daily-stats\" ran (rrn_1):\n- zalo:main:7000000000000000001: not delivered: offline",
	})
	require.NoError(t, err)
	assert.True(t, added)
	assert.Equal(t, inboxstore.Open, first.State)
	assert.Equal(t, inboxstore.Assignee{Kind: inboxstore.Me}, first.Assignee)
	assert.Equal(t, inboxstore.Actor{Kind: inboxstore.System, ID: "routines"}, first.CreatedBy)
	assert.Equal(t, inboxstore.FromChat, first.Source.Kind)
	assert.Equal(t, w.chat, first.Source.ID)
	assert.Equal(t, &inboxstore.Link{Kind: inboxstore.LinkRun, Ref: "rrn_1"}, first.Source.Ref)

	again, added, err := w.inbox.TellRoutineDelivery(ctx, inboxstore.DeliveryNotice{
		RunID:  "rrn_1",
		ChatID: w.chat,
		Title:  `Routine "daily-stats" delivery is unknown`,
		Notes:  "different notes",
	})
	require.NoError(t, err)
	assert.False(t, added, "a second notice for the same run is ignored")
	assert.Equal(t, first.ID, again.ID)
	assert.Equal(t, first.Revision, again.Revision)
	assert.Equal(t, first.Notes, again.Notes)

	// Closing the item still keeps the run's idempotency key so re-entry never adds a duplicate.
	_, err = w.inbox.Drop(ctx, inboxstore.Change{Actor: owner, ID: first.ID, Revision: first.Revision}, "checked", nil)
	require.NoError(t, err)

	afterClose, added, err := w.inbox.TellRoutineDelivery(ctx, inboxstore.DeliveryNotice{
		RunID:  "rrn_1",
		ChatID: w.chat,
		Title:  `Routine "daily-stats" delivery failed`,
		Notes:  "after close",
	})
	require.NoError(t, err)
	assert.False(t, added)
	assert.Equal(t, first.ID, afterClose.ID)
	assert.Equal(t, inboxstore.Dropped, afterClose.State)

	// Without a Routine chat, the source falls back to FromRoutine with the run ID.
	noChat, added, err := w.inbox.TellRoutineDelivery(ctx, inboxstore.DeliveryNotice{
		RunID: "rrn_2",
		Title: `Routine "orphan-stats" delivery failed`,
		Notes: "- zalo:main:7000000000000000001: not delivered",
	})
	require.NoError(t, err)
	assert.True(t, added)
	assert.Equal(t, inboxstore.FromRoutine, noChat.Source.Kind)
	assert.Equal(t, "rrn_2", noChat.Source.ID)
	assert.Equal(t, &inboxstore.Link{Kind: inboxstore.LinkRun, Ref: "rrn_2"}, noChat.Source.Ref)

	// Invalid inputs are refused.
	_, _, err = w.inbox.TellRoutineDelivery(ctx, inboxstore.DeliveryNotice{Title: "missing run"})
	require.ErrorIs(t, err, storeerr.ErrInvalid)
	_, _, err = w.inbox.TellRoutineDelivery(ctx, inboxstore.DeliveryNotice{RunID: "rrn_3", Title: "   "})
	require.ErrorIs(t, err, storeerr.ErrInvalid)
	assert.Zero(t, emitted, "delivery notices must not emit inbox.item_created")
}

// Scenario (issue #2272): caller-chosen idempotency keys cannot claim the reserved hypomnema: system namespace,
// keeping routine delivery, account, and sign-in keys apart from caller items.
func TestCreateRefusesReservedSystemIdempotencyKeys(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	for _, key := range []string{
		"hypomnema:routine-delivery:rrn_1",
		"hypomnema:account:codex:ws_1",
		"hypomnema:signin:lark:me",
	} {
		_, err := w.inbox.Create(ctx, owner, inboxstore.NewTodo{
			Title:          "Caller item",
			State:          inboxstore.Open,
			Source:         inboxstore.Source{Kind: inboxstore.ByHand},
			Assignee:       me,
			IdempotencyKey: key,
		})
		require.ErrorIs(t, err, storeerr.ErrInvalid, "caller key %q must be refused", key)
	}

	notice, added, err := w.inbox.TellRoutineDelivery(ctx, inboxstore.DeliveryNotice{
		RunID:  "rrn_1",
		ChatID: w.chat,
		Title:  `Routine "daily-stats" delivery failed`,
		Notes:  "- zalo:main:7000000000000000001: not delivered: offline",
	})
	require.NoError(t, err)
	assert.True(t, added)
	assert.Equal(t, &inboxstore.Link{Kind: inboxstore.LinkRun, Ref: "rrn_1"}, notice.Source.Ref)
}

// Scenario (issue #2272): even if a pre-existing row already holds hypomnema:routine-delivery:<run-id> with another
// idempotency hash (e.g. from before system keys were reserved), TellRoutineDelivery treats it as already told rather
// than returning ErrConflict and rolling back run settlement.
func TestTellRoutineDeliveryTreatsPreexistingKeyAsAlreadyTold(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	existing, err := w.inbox.Create(ctx, owner, inboxstore.NewTodo{
		Title:          "Legacy caller item",
		State:          inboxstore.Open,
		Source:         inboxstore.Source{Kind: inboxstore.ByHand},
		Assignee:       me,
		IdempotencyKey: "legacy-key",
	})
	require.NoError(t, err)

	_, err = w.db.ExecContext(ctx,
		`UPDATE todos SET idempotency_key = ? WHERE id = ?`,
		"hypomnema:routine-delivery:rrn_legacy", existing.ID,
	)
	require.NoError(t, err)

	got, added, err := w.inbox.TellRoutineDelivery(ctx, inboxstore.DeliveryNotice{
		RunID:  "rrn_legacy",
		ChatID: w.chat,
		Title:  `Routine "daily-stats" delivery is unknown`,
		Notes:  "- zalo:main:7000000000000000001: unknown",
	})
	require.NoError(t, err)
	assert.False(t, added)
	assert.Equal(t, existing.ID, got.ID)
}
