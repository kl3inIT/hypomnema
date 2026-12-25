package orchestration

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// lateHead is a push the worker of c made, whose evidence met a passing error: the node keeps the report and sends it
// again under its id.
func (w *world) lateHead(taskID string, c NodeCall) (NodeCall, PublishedHead) {
	w.t.Helper()

	report := w.again(c)
	head := PublishedHead{Branch: "hyp/" + taskID, SHA: "0123456789012345678901234567890123456789"}

	passing, cancel := context.WithCancel(w.t.Context())
	cancel()
	require.ErrorIs(w.t, w.s.RecordPublishedHead(passing, report, head), context.Canceled)

	return report, head
}

func (w *world) publishedHeads() []PublishedHead {
	w.t.Helper()

	heads, err := w.s.ListPublishedHeads(w.t.Context(), w.run.ID)
	require.NoError(w.t, err)

	return heads
}

// Scenario (issue #2929): push evidence that met a passing error arrives after its Dispatch settled. It still
// attributes the head after every ending but one: the hour that ran out after a lost lease on a node still silent.
func TestLatePushEvidenceIsRefusedOnlyAfterNodeSilence(t *testing.T) {
	t.Parallel()

	hourPasses := func(w *world) {
		w.advance(UnknownTimeout)
	}

	for _, tt := range []struct {
		name    string
		settle  func(w *world, d Dispatch, c NodeCall)
		status  DispatchStatus
		refused bool
	}{
		{name: "a normal end", status: DispatchSucceeded, settle: func(w *world, _ Dispatch, c NodeCall) {
			require.NoError(w.t, w.finish(c, success("done")))
		}},
		{name: "the no-progress reap of a connected worker", status: DispatchFailed,
			settle: func(w *world, d Dispatch, c NodeCall) {
				for elapsed := time.Duration(0); elapsed < ZombieNoProgressAfter; elapsed += time.Minute {
					w.advance(time.Minute)
					w.heartbeat(c)
				}

				require.Equal(w.t, []string{d.ID}, w.reap().Lost)
			}},
		{name: "a hello that left it out", status: DispatchFailed, settle: func(w *world, _ Dispatch, _ NodeCall) {
			w.loseLease()
			w.connect(nil)
		}},
		{name: "the hour of an unreported exit, the node in contact", status: DispatchFailed,
			settle: func(w *world, d Dispatch, c NodeCall) {
				require.NoError(w.t, w.s.ReportExited(w.t.Context(), w.again(c)))
				hourPasses(w)
				w.alive(w.node)
				require.Equal(w.t, []string{d.ID}, w.reap().Lost)
			}},
		{name: "the hour of an unreported exit, the node silent", status: DispatchFailed,
			settle: func(w *world, d Dispatch, c NodeCall) {
				require.NoError(w.t, w.s.ReportExited(w.t.Context(), w.again(c)))
				hourPasses(w)
				require.Equal(w.t, []string{d.ID}, w.reap().Lost)
			}},
		{name: "the hour of a lost lease, the node in contact a minute before", status: DispatchFailed,
			settle: func(w *world, d Dispatch, _ NodeCall) {
				w.loseLease()
				w.advance(UnknownTimeout - time.Minute)
				w.alive(w.node)
				w.advance(time.Minute)
				require.Equal(w.t, []string{d.ID}, w.reap().Lost)
			}},
		{name: "the hour of a lost lease, the node silent", status: DispatchFailed, refused: true,
			settle: func(w *world, d Dispatch, _ NodeCall) {
				w.loseLease()
				hourPasses(w)
				require.Equal(w.t, []string{d.ID}, w.reap().Lost)
			}},
		{name: "the hour of a lost lease, the node heard once and silent again", status: DispatchFailed, refused: true,
			settle: func(w *world, d Dispatch, _ NodeCall) {
				w.loseLease()
				w.advance(5 * time.Minute)
				w.alive(w.node)
				w.advance(UnknownTimeout - 5*time.Minute)
				require.Equal(w.t, []string{d.ID}, w.reap().Lost)
			}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			_, task := newRepoTask(t, w)
			d, c := w.start(task.ID)
			report, head := w.lateHead(task.ID, c)

			tt.settle(w, d, c)
			require.Equal(t, tt.status, w.dispatchOf(d.ID).Status)

			w.alive(w.node)
			err := w.s.RecordPublishedHead(t.Context(), report, head)

			if tt.refused {
				require.ErrorIs(t, err, ErrConflict)
				require.ErrorIs(t, w.s.RecordPublishedHead(t.Context(), w.again(c), head), ErrConflict)
				assert.Empty(t, w.publishedHeads())

				return
			}

			require.NoError(t, err)
			assert.Equal(t, []PublishedHead{head}, w.publishedHeads())
		})
	}
}

// Scenario (issue #2929): a node comes back after its Dispatch ended for its silence. A report answered before the
// silence and sent again gets its first answer, the last transcript items are kept, and the checkpoints still answer.
func TestWhatChangesNoStateIsTakenAfterNodeSilence(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	rpc := &fakeCheckpointRPC{}
	w.s.WithCheckpointRPC(rpc)

	_, task := newRepoTask(t, w)
	d := w.dispatch(task.ID)
	c := w.accept(d)

	started := w.again(c)
	started.Checkpoint = &ReportedCheckpoint{
		Phase: CheckpointPhasePre, RefName: "refs/hypomnema/checkpoints/" + task.ID + "/" + d.ID + "/pre",
		CommitOID: "1111111111111111111111111111111111111111", HeadOID: "0000000000000000000000000000000000000001",
	}
	require.NoError(t, w.s.ReportStarted(ctx, started, "pid:42@1", "sess_1"))

	pushed := w.again(c)
	head := PublishedHead{Branch: "hyp/" + task.ID, SHA: "0123456789012345678901234567890123456789"}
	require.NoError(t, w.s.RecordPublishedHead(ctx, pushed, head))

	beat := w.again(c)
	first, err := w.s.Heartbeat(ctx, beat)
	require.NoError(t, err)

	w.loseLease()
	w.advance(UnknownTimeout)
	require.Equal(t, []string{d.ID}, w.reap().Lost)
	w.alive(w.node)

	require.NoError(t, w.s.ReportStarted(ctx, started, "pid:42@1", "sess_1"))
	require.NoError(t, w.s.RecordPublishedHead(ctx, pushed, head))
	assert.Equal(t, []PublishedHead{head}, w.publishedHeads())

	again, err := w.s.Heartbeat(ctx, beat)
	require.NoError(t, err)
	assert.Equal(t, first.LeaseExpiresAt, again.LeaseExpiresAt)

	last, err := w.s.AddItems(ctx, w.node.ID, d.ID, []Item{{Seq: 1, Kind: ItemMessage, Text: "the last words"}})
	require.NoError(t, err)
	assert.Equal(t, int64(1), last)

	checkpoints, err := w.s.ListTaskCheckpoints(ctx, task.ID)
	require.NoError(t, err)
	require.Len(t, checkpoints, 1)
	_, err = w.s.DiffTaskCheckpoints(ctx, task.ID, checkpoints[0].ID, checkpoints[0].ID, 1000)
	require.NoError(t, err)
	_, err = w.s.RewindTask(ctx, task.ID, checkpoints[0].ID)
	require.NoError(t, err)
}

// Scenario: issue #2929 with #2921. Every agent request reads its key: with the Dispatch's end in the same statement,
// both rows are found by their indexes.
func TestAnAgentKeyIsReadByItsIndexes(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openMigrated(t)
	recorder := &queryRecorder{DB: db}
	_, _ = store.New(recorder).GetAgentSessionByHash(ctx, "hash")

	plan := queryPlan(ctx, t, db, recorder.query, recorder.args...)
	t.Log(plan)
	assert.Contains(t, plan, "SEARCH agent_sessions USING INDEX")
	assert.Contains(t, plan, "SEARCH d USING INDEX sqlite_autoindex_dispatches_1 (id=?)")
	assert.NotContains(t, plan, "SCAN")
}
