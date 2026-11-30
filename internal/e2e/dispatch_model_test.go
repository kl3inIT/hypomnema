package e2e

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// The replays of issue #1464's model (tla/dispatch/DispatchReport.tla): each test plays one path TLC found, one step
// for each of the model's actions, on the real control plane and the real daemon, and checks that the path ends
// where the model says. Each ends as the code behaves at cfc3c083, which breaks the rule "When the worker has
// reported finished, its result is saved, or the Task runs again with a clear reason": its assertions say what a fix
// must change. They change no product code.

// nodeDB opens the node's state file beside a running daemon, as the tests above do.
func (w *world) nodeDB() *statedb.DB {
	w.t.Helper()

	db, err := statedb.Open(w.t.Context(), w.state, time.Now)
	require.NoError(w.t, err)
	w.t.Cleanup(func() { _ = db.Close() })

	return db
}

// heldBy says whether the node still holds the Dispatch.
func heldBy(t *testing.T, db *statedb.DB, id string) bool {
	t.Helper()

	_, err := db.Get(t.Context(), id)
	if err != nil {
		require.ErrorIs(t, err, statedb.ErrNotFound)

		return false
	}

	return true
}

// startRecorded waits until the control plane has the worker's start (the model's NAckStarted done): the Task is
// running from the Dispatch's creation on, so its status does not say it.
func (w *world) startRecorded(id string) {
	w.t.Helper()

	require.Eventually(w.t, func() bool {
		return w.dispatch(id).Status == orchestration.DispatchRunning
	}, wait, 5*time.Millisecond, "the worker's start is recorded")

	db := w.nodeDB()
	require.Eventually(w.t, func() bool {
		starting, err := db.StartPending(w.t.Context(), id)
		require.NoError(w.t, err)

		return !starting
	}, wait, 5*time.Millisecond, "the node has the start's answer")
}

// leaseRunsOut moves the clock past a lease and runs the reaper, as LeaseRunsOut then ReapLease do.
func (w *world) leaseRunsOut() orchestration.Reaped {
	w.t.Helper()

	w.clock.advance(orchestration.LeaseDuration + time.Minute)

	reaped, err := w.svc.Reap(w.t.Context())
	require.NoError(w.t, err)

	return reaped
}

// loops sends StalledErrors identical failing tool calls, as a worker that repeats one error does.
func (w *world) loops(d orchestration.Dispatch) {
	w.t.Helper()

	items := make([]orchestration.Item, 0, 2*orchestration.StalledErrors)
	for i := range orchestration.StalledErrors {
		id := fmt.Sprintf("call_%d", i)
		items = append(items,
			orchestration.Item{Seq: int64(2*i + 1), Kind: orchestration.ItemToolCall, CallID: id, Tool: "Bash",
				Input: json.RawMessage(`{"command":"make test"}`)},
			orchestration.Item{Seq: int64(2*i + 2), Kind: orchestration.ItemToolResult, CallID: id,
				Text: "no rule to make target", Failed: true})
	}

	_, err := w.svc.AddItems(w.t.Context(), d.NodeID, d.ID, items)
	require.NoError(w.t, err)
}

// Scenario: issue #1464, finding 1 (TLC's shortest path, tla/dispatch/README.md). The loop guard stops a worker
// whose last tool calls failed alike, and the worker calls finish before the node hears of the stop. The control
// plane refuses a final report during a stop; the node takes the refusal as the end and forgets the Dispatch, so no
// stop is confirmed and no lease is renewed. The Dispatch ends stop_unknown and its Task blocked, with the result
// gone, until the node next reconnects, whose hello settles it lost.
func TestModelFinding1AFinishDuringALoopStopIsRefusedAndTheTaskWaits(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	worker, task := w.running()
	db := w.nodeDB()

	// LoopStop: the worker's last three tool calls failed alike.
	w.loops(w.dispatch(worker.ID()))
	require.Equal(t, orchestration.DispatchStopping, w.dispatch(worker.ID()).Status)

	// WFinish, NEnded, CPReport (refused), NAckFinal.
	require.NoError(t, worker.Finished(t.Context(), success()))
	require.Eventually(t, func() bool { return !heldBy(t, db, worker.ID()) }, wait, 5*time.Millisecond,
		"the node forgets the Dispatch once its final report is answered")

	d := w.dispatch(worker.ID())
	assert.Equal(t, orchestration.DispatchStopping, d.Status, "the final report was refused during the stop")
	assert.Nil(t, d.Result)

	// LeaseRunsOut, ReapLease.
	reaped := w.leaseRunsOut()
	assert.Contains(t, reaped.StopUnknown, worker.ID())

	d = w.dispatch(worker.ID())
	assert.Equal(t, orchestration.DispatchStopUnknown, d.Status)
	assert.Nil(t, d.Result, "the worker's result is not saved")
	assert.Equal(t, orchestration.TaskBlocked, w.status(task.ID), "the Task does not run again")

	// Nothing more happens while the node stays connected (the model's NotStuck): another sweep changes nothing.
	_ = w.leaseRunsOut()
	assert.Equal(t, orchestration.TaskBlocked, w.status(task.ID))
}

// Scenario: issue #1464, finding 2. The lease lapsed while the node ran its worker; the Dispatch is unknown, the
// node is told to reattach and queues the reattach, and the worker finishes before the reattach is answered, so its
// final report carries the old epoch. The reattach moves the Dispatch to a new epoch, the final report is refused
// as stale, and the node forgets the Dispatch: running again, then unknown, Task blocked, result gone.
//
// The window is one round trip, so the outbox is written as it stands at that step (a reattach, then the final
// report, both at epoch 1) while the daemon is away, as TestRestartDeliversAFinalReportQueuedWhileAway does; the
// daemon then sends it in the same order (openOut).
func TestModelFinding2AFinishQueuedBeforeAReattachsAnswerIsRefusedAsStale(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	first := newFakeRunner()
	stop := w.startNode(first, w.token)
	task := w.task()

	worker := first.worker(t)
	require.NoError(t, worker.Started(t.Context(), "pid:42@1", "sess_1"))
	w.startRecorded(worker.ID())
	require.NoError(t, stop())

	// LeaseLapses, ReapLease.
	reaped := w.leaseRunsOut()
	require.Equal(t, []string{worker.ID()}, reaped.Unknown)

	// Hello said reattach; NDispose queued it; WFinish and NEnded queued the final report at the epoch held.
	db, err := statedb.Open(t.Context(), w.state, time.Now)
	require.NoError(t, err)

	h, err := db.Get(t.Context(), worker.ID())
	require.NoError(t, err)
	require.Equal(t, 1, h.Epoch)
	require.NoError(t, db.Enqueue(t.Context(), nodeproto.Report{
		ReportID: "rep_reattach", Kind: nodeproto.ReportReattach, DispatchID: h.ID, Epoch: h.Epoch,
		Payload: mustMarshal(t, nodeproto.Reattach{ProcessRef: h.ProcessRef}),
	}))
	require.NoError(t, db.End(t.Context(), h.ID, nodeproto.Report{
		ReportID: "rep_finished", Kind: nodeproto.ReportFinished, DispatchID: h.ID, Epoch: h.Epoch,
		Payload: mustMarshal(t, success()),
	}))
	require.NoError(t, db.Close())

	// NOpen, CPReport (the reattach: epoch 2), CPReport (the final report: stale), NAckFinal.
	w.startNode(newFakeRunner(), w.token)
	view := w.nodeDB()
	require.Eventually(t, func() bool { return !heldBy(t, view, worker.ID()) }, wait, 5*time.Millisecond,
		"the node forgets the Dispatch once its final report is answered")

	d := w.dispatch(worker.ID())
	assert.Equal(t, orchestration.DispatchRunning, d.Status, "reattached")
	assert.Equal(t, 2, d.Epoch)
	assert.Nil(t, d.Result, "the final report at epoch 1 was refused")

	// LeaseRunsOut, ReapLease: nothing renews the lease of a Dispatch the node forgot.
	reaped = w.leaseRunsOut()
	assert.Contains(t, reaped.Unknown, worker.ID())
	assert.Nil(t, w.dispatch(worker.ID()).Result, "the worker's result is not saved")
	assert.Equal(t, orchestration.TaskBlocked, w.status(task.ID), "the Task does not run again")
}

// Scenario: issue #1464, finding 3. The node restarts after it queued a reattach and before the reattach was
// answered; its next hello is told to reattach again and queues a second one. The control plane takes the first
// and refuses the second, as the Dispatch is no longer unknown; the node takes the refusal of a reattach for
// "not yours", releases the worker it runs and forgets the Dispatch. A finish the worker then calls is not saved.
func TestModelFinding3ASecondReattachsRefusalReleasesARunningWorker(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	first := newFakeRunner()
	stop := w.startNode(first, w.token)
	task := w.task()

	worker := first.worker(t)
	require.NoError(t, worker.Started(t.Context(), "pid:42@1", "sess_1"))
	w.startRecorded(worker.ID())
	require.NoError(t, stop())

	// LeaseLapses, ReapLease.
	reaped := w.leaseRunsOut()
	require.Equal(t, []string{worker.ID()}, reaped.Unknown)

	// Hello said reattach and NDispose queued it; NodeRestart came before its answer.
	db, err := statedb.Open(t.Context(), w.state, time.Now)
	require.NoError(t, err)

	h, err := db.Get(t.Context(), worker.ID())
	require.NoError(t, err)
	require.NoError(t, db.Enqueue(t.Context(), nodeproto.Report{
		ReportID: "rep_reattach_1", Kind: nodeproto.ReportReattach, DispatchID: h.ID, Epoch: h.Epoch,
		Payload: mustMarshal(t, nodeproto.Reattach{ProcessRef: h.ProcessRef}),
	}))
	require.NoError(t, db.Close())

	// Hello (reattach again), NDispose (a second reattach and the adoption), NOpen, CPReport twice, NAckAccept.
	second := newFakeRunner()
	w.startNode(second, w.token)
	adopted := second.worker(t)
	view := w.nodeDB()
	require.Eventually(t, func() bool {
		return len(second.snapshot().released) == 1 && !heldBy(t, view, worker.ID())
	}, wait, 5*time.Millisecond, "the refused reattach releases the worker and the node forgets the Dispatch")

	d := w.dispatch(worker.ID())
	assert.Equal(t, orchestration.DispatchRunning, d.Status, "the first reattach was taken")
	assert.Equal(t, 2, d.Epoch)

	// WFinish: the worker the node released calls finish; the node holds no Dispatch to end.
	require.ErrorIs(t, adopted.Finished(t.Context(), success()), statedb.ErrNotFound)

	reaped = w.leaseRunsOut()
	assert.Contains(t, reaped.Unknown, worker.ID())
	assert.Nil(t, w.dispatch(worker.ID()).Result, "the worker's result is not saved")
	assert.Equal(t, orchestration.TaskBlocked, w.status(task.ID), "the Task does not run again")
}

func mustMarshal(t *testing.T, v any) json.RawMessage {
	t.Helper()

	b, err := json.Marshal(v)
	require.NoError(t, err)

	return b
}
