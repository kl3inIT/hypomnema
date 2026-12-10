package inboxstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/storeerr"
)

// DeliveryNotice is what the owner is told in the Inbox when a Routine run's delivery outside Hypomnema failed or
// ended unknown (issue #1890, Z3): once per RunID, whatever how often it is called.
type DeliveryNotice struct {
	// RunID identifies the Routine run: a second notice for the same run returns the first item unchanged, even after
	// it closed.
	RunID string
	// ChatID is the chat the Routine was made in, when it has one: the item links to it (FromChat). Empty falls back
	// to FromRoutine with RunID.
	ChatID string
	Title  string
	Notes  string
}

// routineDeliveryHash marks the key as a Routine delivery notice's, never a create's request hash (requestHash's
// sha256).
const routineDeliveryHash = "routine-delivery"

// TellRoutineDelivery adds, as the system, one open owner Inbox item for a Routine run whose external delivery failed
// or ended unknown (issue #1890, Z3), or returns the existing item unchanged (added false) when one already exists for
// that run. It does not emit inbox.item_created, so a Routine with --on inbox.item_created --deliver never re-triggers
// itself into re-delivering.
func (s *Store) TellRoutineDelivery(ctx context.Context, n DeliveryNotice) (t Todo, added bool, err error) {
	err = s.write(ctx, func(q *store.Queries, now int64) error {
		t, added, err = s.TellRoutineDeliveryTx(ctx, q, now, n)

		return err
	})
	if err != nil {
		return Todo{}, false, err
	}

	return t, added, nil
}

// TellRoutineDeliveryTx records the owner Inbox notice inside the transaction that settles the Routine run
// (following AddReviewStallTx), so a shutdown between settling the run and notifying external channels cannot lose the
// Inbox item. It does not emit inbox.item_created.
func (s *Store) TellRoutineDeliveryTx(ctx context.Context, q *store.Queries, now int64, n DeliveryNotice,
) (t Todo, added bool, err error) {
	switch {
	case n.RunID == "" || len(n.RunID) > MaxID:
		return Todo{}, false, fmt.Errorf("%w: a delivery notice has a run id of 1 to %d characters",
			storeerr.ErrInvalid, MaxID)
	case len(n.ChatID) > MaxID:
		return Todo{}, false, fmt.Errorf("%w: a delivery notice's chat id is at most %d characters",
			storeerr.ErrInvalid, MaxID)
	case strings.TrimSpace(n.Title) == "":
		return Todo{}, false, fmt.Errorf("%w: a delivery notice has a title", storeerr.ErrInvalid)
	}

	system := Actor{Kind: System, ID: "routines"}
	key := systemKeyPrefix + "routine-delivery:" + n.RunID

	sourceKind, sourceID := FromRoutine, n.RunID
	if n.ChatID != "" {
		sourceKind, sourceID = FromChat, n.ChatID
	}

	ref, err := optionalJSON(&Link{Kind: LinkRun, Ref: n.RunID})
	if err != nil {
		return Todo{}, false, err
	}

	row, err := q.GetTodoByIdempotencyKey(ctx, nullString(key))

	switch {
	case err == nil:
		// Any existing item holding this key (including a legacy row from before systemKeyPrefix was reserved)
		// is treated as already told so a key collision never rolls back the Routine run's settlement (issue #2272).
		t, err = s.get(ctx, q, row.ID)

		return t, false, err
	case !errors.Is(err, sql.ErrNoRows):
		return Todo{}, false, fmt.Errorf("reading the delivery notice of %s: %w", n.RunID, err)
	}

	id := s.newID("tdo")
	if err := q.InsertTodo(ctx, store.InsertTodoParams{
		ID: id, Title: truncate(strings.TrimSpace(n.Title), MaxTitle), DueKind: DueNone, AssigneeKind: Me,
		State: Open, Notes: truncate(strings.TrimSpace(n.Notes), MaxNotes),
		SourceKind: sourceKind, SourceID: sourceID, SourceRef: ref,
		CreatedByKind: system.Kind, CreatedBy: system.ID,
		IdempotencyKey: nullString(key), IdempotencyHash: nullString(routineDeliveryHash), Now: now,
	}); err != nil {
		return Todo{}, false, fmt.Errorf("adding the delivery notice of %s: %w", n.RunID, err)
	}

	made, err := q.GetTodo(ctx, id)
	if err != nil {
		return Todo{}, false, fmt.Errorf("reading the to-do added: %w", err)
	}

	if err := addEvent(ctx, q, id, now, 1, system, EventCreated, map[string]any{}, fields(made)); err != nil {
		return Todo{}, false, err
	}

	if err := queuePush(ctx, q, now, system, id); err != nil {
		return Todo{}, false, err
	}

	t, err = s.get(ctx, q, id)

	return t, err == nil, err
}
