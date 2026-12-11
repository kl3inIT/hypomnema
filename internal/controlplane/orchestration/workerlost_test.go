package orchestration

import (
	"context"
	"fmt"
	"testing"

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
