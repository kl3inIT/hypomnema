package orchestration

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
)

func (w *world) housekeep() {
	w.t.Helper()
	require.NoError(w.t, w.s.Housekeep(w.t.Context()))
}

func (w *world) count(query string, args ...any) int {
	w.t.Helper()

	var n int
	require.NoError(w.t, w.db.QueryRowContext(w.t.Context(), query, args...).Scan(&n))

	return n
}

// oldDispatch is a Dispatch that settled just over ItemRetention ago and never had an item. The receipts of its calls,
// as old, are gone.
func (w *world) oldDispatch() Dispatch {
	w.t.Helper()

	d, c := w.start(w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0].ID)
	require.NoError(w.t, w.finish(c, success("done")))
	w.advance(ItemRetention + time.Second)
	w.exec("DELETE FROM receipts")

	return d
}

// copies adds n Dispatches like d, copy_00001 on.
func (w *world) copies(d Dispatch, n int) {
	w.t.Helper()

	var columns string
	require.NoError(w.t, w.db.QueryRowContext(w.t.Context(),
		"SELECT group_concat(name, ', ') FROM pragma_table_info('dispatches') WHERE name <> 'id'").Scan(&columns))
	w.exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
		INSERT INTO dispatches (id, `+columns+`) SELECT printf('copy_%05d', i), `+columns+`
		FROM n JOIN dispatches ON id = ?`, n, d.ID)
}

// items gives a Dispatch the items first to last.
func (w *world) items(id string, first, last int) {
	w.t.Helper()

	w.exec(`WITH RECURSIVE n(i) AS (SELECT ?1 UNION ALL SELECT i + 1 FROM n WHERE i < ?2)
		INSERT INTO dispatch_items (dispatch_id, seq, kind, data, created_at) SELECT ?3, i, 'message', '{}', 1 FROM n`,
		first, last, id)
}

func (w *world) itemsOf(id string) int {
	w.t.Helper()

	return w.count("SELECT count(*) FROM dispatch_items WHERE dispatch_id = ?", id)
}

// dropped says whether a Dispatch is marked as having no item left.
func (w *world) dropped(id string) bool {
	w.t.Helper()

	return w.count("SELECT items_dropped_at IS NOT NULL FROM dispatches WHERE id = ?", id) == 1
}

func (w *world) droppedCount() int {
	w.t.Helper()

	return w.count("SELECT count(*) FROM dispatches WHERE items_dropped_at IS NOT NULL")
}

// receipts adds n receipts, every fifth an ask, at times spread over ties and unlike their rowids.
func (w *world) receipts(prefix string, n int, newest time.Time) {
	w.t.Helper()

	w.exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?1)
		INSERT INTO receipts (caller, request_id, method, payload_hash, response, created_at)
		SELECT 'node', ?2 || i, CASE WHEN i % 5 = 0 THEN 'ask' ELSE 'heartbeat' END, 'h', '{}', ?3 - (i * 7919 % ?1) / 7
		FROM n`, n, prefix, newest.UnixMilli())
}

func (w *world) maskVersion() {
	w.t.Helper()

	w.exec(`INSERT INTO vault_mask_versions (id, secret_id, version_number, payload_keys, encryption_scheme, key_id,
		encrypted_dek, encrypted_dek_nonce, nonce, ciphertext, created_at, secret_kind)
		VALUES ('v_1', 's_1', 1, '[]', 's', 'k', x'00', x'00', x'00', x'00', 1, 'generic')`)
}

// Clean-up alone being due does not make the reaper take the writer (issue #2921).
func TestReapLeavesTheCleanUpToTheHousekeeping(t *testing.T) {
	t.Parallel()

	for name, due := range map[string]func(*world, Dispatch){
		"old receipts": func(w *world, _ Dispatch) { w.receipts("old", 5, w.clock.now.Add(-ReceiptRetention-time.Second)) },
		"too many receipts": func(w *world, _ Dispatch) {
			w.receipts("r", 12_501, w.clock.now) // 10,001 of them no asks
		},
		"old items":              func(w *world, d Dispatch) { w.items(d.ID, 1, 3) },
		"an unused mask version": func(w *world, _ Dispatch) { w.maskVersion() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			d := w.oldDispatch()
			w.reap() // what the time that passed made due for the reaper itself

			s, log := w.observed()
			s.destroyUnusedMaskVersions = vault.DestroyUnusedMaskVersionsTx

			due(w, d)

			rows := func() int {
				return w.count(`SELECT (SELECT count(*) FROM receipts) + (SELECT count(*) FROM dispatch_items)
					+ (SELECT count(*) FROM vault_mask_versions)`)
			}
			held := rows()

			_, err := s.Reap(t.Context())
			require.NoError(t, err)
			assert.Empty(t, log.writes())
			assert.Equal(t, held, rows())

			require.NoError(t, s.Housekeep(t.Context()))
			assert.Less(t, rows(), held, "the housekeeping does it")

			log.reset()
			require.NoError(t, s.Housekeep(t.Context()))
			assert.Empty(t, log.writes(), "nothing is left to do")
		})
	}
}

// A pass keeps the receipts the reaper's two statements kept: those within ReceiptRetention, and of these the newest
// ReceiptKeep and every ask, the later rowid first at equal times.
func TestHousekeepingKeepsTheReceiptsTheReaperKept(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.receipts("old", 1_300, w.clock.now.Add(-ReceiptRetention-time.Millisecond))
		w.receipts("new", 14_000, w.clock.now)

		kept := func(db interface {
			QueryRowContext(context.Context, string, ...any) *sql.Row
		},
		) string {
			var ids string
			require.NoError(t, db.QueryRowContext(t.Context(),
				"SELECT group_concat(rowid) FROM (SELECT rowid FROM receipts ORDER BY rowid)").Scan(&ids))

			return ids
		}

		tx, err := w.db.BeginTx(t.Context(), nil)
		require.NoError(t, err)
		_, err = tx.ExecContext(t.Context(), "DELETE FROM receipts WHERE created_at < ?",
			w.clock.now.Add(-ReceiptRetention).UnixMilli())
		require.NoError(t, err)
		_, err = tx.ExecContext(t.Context(), `DELETE FROM receipts WHERE rowid IN (SELECT rowid FROM receipts
			WHERE method <> 'ask' ORDER BY created_at DESC, rowid DESC LIMIT -1 OFFSET ?)`, ReceiptKeep)
		require.NoError(t, err)
		want := kept(tx)
		require.NoError(t, tx.Rollback())

		s, log := w.observed()
		require.NoError(t, s.Housekeep(t.Context()))
		assert.Len(t, log.writes(), 4, "1,300 by age and 1,200 by count, 1,000 a transaction")
		assert.Equal(t, 12_800, w.count("SELECT count(*) FROM receipts"))
		assert.Equal(t, want, kept(w.db))
	})
}

func gaps(times []time.Time) []time.Duration {
	var out []time.Duration
	for i := 1; i < len(times); i++ {
		out = append(out, times[i].Sub(times[i-1]))
	}

	return out
}

// The first pass marks the history 100 Dispatches at a time, with a pause between two batches.
func TestHousekeepingMarksOldDispatchesInBatches(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.copies(w.oldDispatch(), 249)

		s, log := w.observed()
		random := []float64{0, 0.5}
		s.random = func() float64 {
			r := random[0]
			random = random[1:]

			return r
		}
		require.NoError(t, s.Housekeep(t.Context()))
		assert.Equal(t, []time.Duration{50 * time.Millisecond, 525 * time.Millisecond}, gaps(log.writes()))
		assert.Equal(t, 250, w.droppedCount())
	})
}

// A Dispatch with more items than a batch holds is marked by the transaction that removes its last one.
func TestHousekeepingMarksADispatchOnceItsLastItemIsGone(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		d := w.oldDispatch()
		w.items(d.ID, 1, 450)

		s, log := w.observed()
		done := make(chan error, 1)

		go func() { done <- s.Housekeep(t.Context()) }()

		for _, left := range []int{250, 50} {
			synctest.Wait()
			assert.Equal(t, left, w.itemsOf(d.ID))
			assert.False(t, w.dropped(d.ID))
			time.Sleep(time.Second)
		}

		synctest.Wait()
		require.NoError(t, <-done)
		assert.Len(t, log.writes(), 3)
		assert.Zero(t, w.itemsOf(d.ID))
		assert.True(t, w.dropped(d.ID))
	})
}

// Ending the loop during a pause ends the pass, and what its batches committed stays.
func TestHousekeepingStopsInAPause(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.copies(w.oldDispatch(), 249)

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)

		go func() { done <- w.s.Housekeep(ctx) }()

		synctest.Wait()
		cancel()
		require.ErrorIs(t, <-done, context.Canceled)
		assert.Equal(t, 100, w.droppedCount())
	})
}

// A batch that fails keeps its items and its marks as they were.
func TestAFailedHousekeepingBatchChangesNothing(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.copies(w.oldDispatch(), 2)
	w.items("copy_00001", 1, 3)
	w.items("copy_00002", 1, 3)
	w.exec(`CREATE TRIGGER fail_copy_2 BEFORE UPDATE OF items_dropped_at ON dispatches WHEN NEW.id = 'copy_00002'
		BEGIN SELECT RAISE(ABORT, 'made to fail'); END`)

	require.ErrorContains(t, w.s.Housekeep(t.Context()), "made to fail")
	assert.Equal(t, 6, w.count("SELECT count(*) FROM dispatch_items"))
	assert.Zero(t, w.droppedCount())
}

// An item that comes between the read of the candidates and their batch is seen by the batch: it goes too, or, when
// the batch is full without it, it keeps the Dispatch unmarked. A Dispatch not old enough is left whatever was read.
func TestAnItemInsertedAfterTheCandidatesWereRead(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ held, left int }{
		"the batch has room": {held: 0, left: 0},
		"the batch is full":  {held: 200, left: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			d := w.oldDispatch()
			young, c := w.start(w.tasks(NewTask{Ref: "b", Profile: "implementer", Spec: "b"})[0].ID)
			require.NoError(t, w.finish(c, success("done")))
			w.items(young.ID, 1, 1)

			if tc.held > 0 {
				w.items(d.ID, 1, tc.held)
			}

			before := w.clock.now.Add(-ItemRetention).UnixMilli()
			ids, err := w.s.dispatchesWithOldItems(t.Context(), before)
			require.NoError(t, err)
			require.Equal(t, []string{d.ID}, ids)

			_, err = w.s.AddItems(t.Context(), w.node.ID, d.ID,
				[]Item{{Seq: int64(tc.held) + 1, Kind: ItemMessage, Text: "late"}})
			require.NoError(t, err)

			full, err := w.s.dropItems(t.Context(), append([]string{young.ID}, ids...), before)
			require.NoError(t, err)
			assert.Equal(t, tc.left > 0, full)
			assert.Equal(t, tc.left, w.itemsOf(d.ID))
			assert.Equal(t, tc.left == 0, w.dropped(d.ID))
			assert.Equal(t, 1, w.itemsOf(young.ID))
			assert.False(t, w.dropped(young.ID))
		})
	}
}

// The last items of a worker can come after its Dispatch was cleaned: the mark goes in the transaction that stores
// them, and the next pass removes them. An item the Dispatch already holds changes nothing.
func TestALateItemMakesACleanedDispatchDueAgain(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	d := w.oldDispatch()
	w.housekeep()
	require.True(t, w.dropped(d.ID))

	const insert = "INSERT INTO dispatch_items (dispatch_id, seq, kind, data, created_at) VALUES (?, 9, 'notice', '{}', 1)"

	tx, err := w.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, insert, d.ID)
	require.NoError(t, err)

	var marked bool
	require.NoError(t, tx.QueryRowContext(ctx, "SELECT items_dropped_at IS NOT NULL FROM dispatches WHERE id = ?",
		d.ID).Scan(&marked))
	assert.False(t, marked, "cleared in the inserting transaction")
	require.NoError(t, tx.Rollback())
	assert.True(t, w.dropped(d.ID), "an insert rolled back leaves the mark")

	late := []Item{{Seq: 1, Kind: ItemMessage, Text: "late"}}
	last, err := w.s.AddItems(ctx, w.node.ID, d.ID, late)
	require.NoError(t, err)
	assert.EqualValues(t, 1, last)
	assert.False(t, w.dropped(d.ID))

	// The mark is put back by hand to see that the same item sent again does not touch it.
	w.exec("UPDATE dispatches SET items_dropped_at = 1 WHERE id = ?", d.ID)
	last, err = w.s.AddItems(ctx, w.node.ID, d.ID, late)
	require.NoError(t, err)
	assert.EqualValues(t, 1, last)
	assert.Equal(t, 1, w.itemsOf(d.ID))
	assert.True(t, w.dropped(d.ID), "nothing was inserted")
	w.exec("UPDATE dispatches SET items_dropped_at = NULL WHERE id = ?", d.ID)

	w.housekeep()
	assert.Zero(t, w.itemsOf(d.ID))
	assert.True(t, w.dropped(d.ID))
}

// A rewind of a Task whose transcript is gone adds its notice to a marked Dispatch.
func TestARewindNoticeMakesACleanedDispatchDueAgain(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	w.s.WithCheckpointRPC(&fakeCheckpointRPC{})
	_, task := newRepoTask(t, w)
	d := w.dispatch(task.ID)
	c := w.accept(d)

	checkpoint := func(phase CheckpointPhase, n string) NodeCall {
		call := w.again(c)
		call.Checkpoint = &ReportedCheckpoint{
			Phase: phase, RefName: fmt.Sprintf("refs/hypomnema/checkpoints/%s/%s/%s", task.ID, d.ID, phase),
			CommitOID: strings.Repeat("a", 39) + n, HeadOID: strings.Repeat("0", 39) + n,
		}

		return call
	}
	require.NoError(t, w.s.ReportStarted(ctx, checkpoint(CheckpointPhasePre, "1"), "pid:1", "sess_1"))
	require.NoError(t, w.s.ReportFinished(ctx, checkpoint(CheckpointPhasePost, "2"), success("done")))

	w.advance(ItemRetention + time.Second)
	w.housekeep()
	require.True(t, w.dropped(d.ID))

	checkpoints, err := w.s.ListTaskCheckpoints(ctx, task.ID)
	require.NoError(t, err)
	_, err = w.s.RewindTask(ctx, task.ID, checkpoints[0].ID)
	require.NoError(t, err)
	assert.Equal(t, 1, w.itemsOf(d.ID))
	assert.False(t, w.dropped(d.ID))

	w.housekeep()
	assert.Zero(t, w.itemsOf(d.ID))
	assert.True(t, w.dropped(d.ID))
}

// What a pass reads does not grow with the Dispatches already cleaned: they are not in the index it reads.
func TestCleanedDispatchesAreNotReadAgain(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.copies(w.oldDispatch(), 4_999)
	w.exec("UPDATE dispatches SET items_dropped_at = 1")

	s, log := w.observed()
	before := w.clock.now.Add(-ItemRetention).UnixMilli()
	ids, err := s.dispatchesWithOldItems(t.Context(), before)
	require.NoError(t, err)
	assert.Empty(t, ids)
	require.Len(t, log.queries, 1)

	plan := queryPlan(t.Context(), t, w.db, log.queries[0], before, 100)
	assert.Equal(t, "SEARCH dispatches USING INDEX dispatches_items_kept (settled_at<?)", plan)
	assert.Zero(t, w.count("SELECT sum(ncell) FROM dbstat WHERE name = 'dispatches_items_kept'"), "the index is empty")
}

// lockedLog is a log the loop writes while the test reads it.
type lockedLog struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.text.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.text.String()
}

// The first pass comes a minute after the start and the next ones ten minutes after the end of the one before; a pass
// that failed is logged and tried again at the next one.
func TestTheHousekeepingLoop(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		d := w.oldDispatch()
		w.copies(d, 149)
		w.exec(`CREATE TRIGGER fail_all BEFORE UPDATE OF items_dropped_at ON dispatches WHEN NEW.items_dropped_at IS NOT NULL
			BEGIN SELECT RAISE(ABORT, 'made to fail'); END`)
		w.s.random = func() float64 { return 0 }

		var logged lockedLog

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})

		go func() {
			defer close(done)
			w.s.HousekeepLoop(ctx, slog.New(slog.NewTextHandler(&logged, nil)))
		}()

		after := func(d time.Duration) {
			time.Sleep(d)
			synctest.Wait()
		}

		after(time.Minute - time.Millisecond)
		assert.Empty(t, logged.String())
		after(time.Millisecond)
		assert.Contains(t, logged.String(), "made to fail")

		w.exec("DROP TRIGGER fail_all")
		after(10*time.Minute - time.Millisecond)
		assert.Zero(t, w.droppedCount())
		after(time.Millisecond)
		assert.Equal(t, 100, w.droppedCount())
		after(50 * time.Millisecond) // the pause; the pass ends here
		assert.Equal(t, 150, w.droppedCount())

		w.items(d.ID, 1, 1)
		after(10*time.Minute - time.Millisecond)
		assert.Equal(t, 1, w.itemsOf(d.ID))
		after(time.Millisecond)
		assert.Zero(t, w.itemsOf(d.ID))

		cancel()
		<-done
	})
}
