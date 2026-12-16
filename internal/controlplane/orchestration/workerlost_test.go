package orchestration

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario (issue #2576, item 6): a node's heartbeat says the worker's shim is gone while live processes of its
// verified scope remain and its stop is not proven. The Dispatch shows "worker lost, stop not proven" with the last
// scope count, nothing ends, and the owner is told once: a later sweep refreshes the count silently, and a control
// plane restarted over the same database does not tell him again. A later beat that no longer says so clears the
// state, as a proven stop does on the node.
func TestALostWorkerHeartbeatShowsTheStateAndTellsTheOwnerOnce(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Spec: "Add the /health handler\nwith a test"})[0]
	d, c := w.start(task.ID)

	var alerts []WorkerLostAlert
	w.s.WithWorkerLost(func(_ context.Context, a WorkerLostAlert) { alerts = append(alerts, a) })

	lost := func(processes int) NodeCall {
		call := w.again(c)
		call.WorkerLost, call.WorkerLostProcesses = true, processes

		return call
	}

	_, err := w.s.Heartbeat(t.Context(), lost(3))
	require.NoError(t, err)

	got := w.dispatchOf(d.ID)
	assert.True(t, got.WorkerLost)
	assert.Equal(t, 3, got.WorkerLostProcesses)
	assert.Equal(t, DispatchRunning, got.Status, "a lost worker ends nothing")
	assert.Equal(t, TaskRunning, w.task(task.ID).Status)

	require.Len(t, alerts, 1)
	assert.Equal(t, w.node.ID, alerts[0].NodeID)
	assert.Equal(t, "node_a", alerts[0].Node)
	assert.Equal(t, d.ID, alerts[0].DispatchID)
	assert.Equal(t, task.ID, alerts[0].TaskID)
	assert.Equal(t, "Add the /health handler", alerts[0].Task)
	assert.Equal(t, 3, alerts[0].Processes)

	// A second sweep refreshes the live count and tells him nothing.
	_, err = w.s.Heartbeat(t.Context(), lost(5))
	require.NoError(t, err)
	assert.Equal(t, 5, w.dispatchOf(d.ID).WorkerLostProcesses)
	assert.Len(t, alerts, 1)

	// A control plane that restarted over the same database does not tell him again.
	restarted := New(w.db, w.clock, func(prefix string) string { return fmt.Sprintf("%s_restart", prefix) })
	var again []WorkerLostAlert
	restarted.WithWorkerLost(func(_ context.Context, a WorkerLostAlert) { again = append(again, a) })

	_, err = restarted.Heartbeat(t.Context(), lost(5))
	require.NoError(t, err)
	assert.Empty(t, again)

	// The stop is proven on the node: the beat no longer says lost, and the board's state ends.
	noLongerLost := w.again(c)
	_, err = w.s.Heartbeat(t.Context(), noLongerLost)
	require.NoError(t, err)

	got = w.dispatchOf(d.ID)
	assert.False(t, got.WorkerLost)
	assert.Zero(t, got.WorkerLostProcesses)
	assert.Len(t, alerts, 1, "the Dispatch never tells him twice")
}

// Scenario (issue #2576): the owner cancels the Task of a lost worker and the node proves its stop (the retried stop
// or the owner's verified-scope kill empties the scope). The node reports the stop and forgets the Dispatch, so no
// later beat says it is no longer lost: the settled Dispatch must not keep the state.
func TestAProvenStopEndsTheLostWorkerState(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Spec: "a"})[0]
	d, c := w.start(task.ID)

	call := w.again(c)
	call.WorkerLost, call.WorkerLostProcesses = true, 9324
	_, err := w.s.Heartbeat(t.Context(), call)
	require.NoError(t, err)
	require.True(t, w.dispatchOf(d.ID).WorkerLost)

	require.NoError(t, w.s.CancelTask(t.Context(), task.ID, AddressOwner))
	require.NoError(t, w.s.ReportStopped(t.Context(), w.again(c)))

	got := w.dispatchOf(d.ID)
	assert.Equal(t, DispatchCanceled, got.Status)
	assert.False(t, got.WorkerLost, "a proven stop ends the state")
	assert.Zero(t, got.WorkerLostProcesses)
}

// Scenario (issue #2576): the owner's verified-scope kill confirms the lost worker's end, which the node reports as
// an exit; the Dispatch's end clears the state.
func TestAnExitAfterTheOwnersKillEndsTheLostWorkerState(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Spec: "a"})[0]
	d, c := w.start(task.ID)

	call := w.again(c)
	call.WorkerLost, call.WorkerLostProcesses = true, 42
	_, err := w.s.Heartbeat(t.Context(), call)
	require.NoError(t, err)

	require.NoError(t, w.s.ReportExited(t.Context(), w.again(c)))

	got := w.dispatchOf(d.ID)
	assert.NotEqual(t, DispatchRunning, got.Status)
	assert.False(t, got.WorkerLost, "the Dispatch's end clears the state")
	assert.Zero(t, got.WorkerLostProcesses)
}

// Scenario (issue #2576): a lost worker makes no progress, as its shim is dead, while its processes live on. The
// reaper's no-progress sweep never fails it: only a proven stop ends it.
func TestTheReaperNeverFailsALostWorker(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]
	d, c := w.start(task.ID)

	for elapsed := time.Duration(0); elapsed < ZombieNoProgressAfter; elapsed += time.Minute {
		w.advance(time.Minute)

		call := w.again(c)
		call.WorkerLost, call.WorkerLostProcesses = true, 9324
		_, err := w.s.Heartbeat(t.Context(), call)
		require.NoError(t, err)
	}

	r := w.reap()
	assert.Empty(t, r.Lost)

	got := w.dispatchOf(d.ID)
	assert.Equal(t, DispatchRunning, got.Status, "a lost worker is not a zombie")
	assert.True(t, got.WorkerLost)
	assert.Equal(t, TaskRunning, w.task(task.ID).Status)
}

// Scenario (issue #2621): a node reports a negative live count. The store keeps 0, and the owner is told the same.
func TestALostWorkersNegativeCountIsToldAsStored(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Spec: "work"})[0]
	d, c := w.start(task.ID)

	var alerts []WorkerLostAlert
	w.s.WithWorkerLost(func(_ context.Context, a WorkerLostAlert) { alerts = append(alerts, a) })

	call := w.again(c)
	call.WorkerLost, call.WorkerLostProcesses = true, -1
	_, err := w.s.Heartbeat(t.Context(), call)
	require.NoError(t, err)

	assert.Zero(t, w.dispatchOf(d.ID).WorkerLostProcesses)
	require.Len(t, alerts, 1)
	assert.Zero(t, alerts[0].Processes)
}
