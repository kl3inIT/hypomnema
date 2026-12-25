package e2e

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// The cancel deadline of issue #2929, row 11, with the real control plane and daemon and the switch off.

func (r *silentRig) cancel(id string) {
	r.t.Helper()
	require.NoError(r.t, r.svc.CancelTask(r.t.Context(), r.dispatch(id).TaskID, orchestration.AddressOwner))
}

// Scenario: the control plane is away for 20 minutes while the node is well. The owner cancels before the node's first
// hello. The cancel does not end by the control plane's own absence: the node, back, is asked to stop its worker, and
// its confirmation ends the Dispatch.
func TestACancelBeforeAHealthyNodesHelloIsConfirmedByTheNode(t *testing.T) {
	t.Parallel()

	r := newSilentRigWith(t, false)
	id := r.begin(orchestration.NewTask{Ref: "a"})
	r.cut()
	r.advance(20 * time.Minute)
	r.restart()
	require.Empty(t, r.pass(15*time.Second))
	r.cancel(id)
	require.Empty(t, r.pass(orchestration.SilentHandoverAfter-30*time.Second))
	require.Equal(t, orchestration.DispatchUnknown, r.dispatch(id).Status)

	r.line.set(false)
	r.eventually("the node is asked to stop its worker", func() bool {
		return slices.Contains(r.runner.snapshot().stops, id)
	})
	r.pass(15 * time.Second)
	require.Equal(t, orchestration.DispatchStopping, r.dispatch(id).Status)

	r.runner.mu.Lock()
	worker := r.runner.workers[id]
	r.runner.mu.Unlock()
	require.NoError(t, worker.Stopped(t.Context(), nodeproto.Stopped{}))
	r.eventually("the confirmed stop ends the Dispatch", func() bool {
		return r.dispatch(id).Status == orchestration.DispatchCanceled
	})
	assert.Nil(t, r.dispatch(id).Result, "nothing says that the stop was not confirmed")
}

// Scenario: the node falls silent under a pending cancel. At 17:00 the Dispatch ends canceled, "stop not confirmed", and
// both of the worker's keys are refused. The node comes back later with the worker still running: its hello is told to
// release it, and the record stays.
func TestASilentNodeBackAfterItsCancelEndedReleasesTheWorker(t *testing.T) {
	t.Parallel()

	r := newSilentRigWith(t, false)
	id := r.begin(orchestration.NewTask{Ref: "a"})
	keys, epoch := r.offer(id), r.dispatch(id).Epoch
	r.cut()
	r.pass(2 * time.Minute)
	r.cancel(id)

	r.pass(orchestration.SilentHandoverAfter - 2*time.Minute - 15*time.Second)
	require.Equal(t, orchestration.DispatchUnknown, r.dispatch(id).Status)
	r.keysAnswer(keys, http.StatusOK)

	r.pass(15 * time.Second)
	ended := r.dispatch(id)
	require.Equal(t, orchestration.DispatchCanceled, ended.Status)
	require.NotNil(t, ended.Result)
	assert.Contains(t, ended.Result.Summary, "stop not confirmed")
	r.keysAnswer(keys, http.StatusUnauthorized)

	r.line.set(false)
	r.eventually("the node back releases the worker", func() bool { return slices.Contains(r.released(), id) })
	r.eventually("and forgets its Dispatch", func() bool {
		held, err := r.state.List(t.Context())
		require.NoError(t, err)

		return len(held) == 0
	})
	require.ErrorIs(t, r.svc.ReportFinished(t.Context(), orchestration.NodeCall{
		NodeID: r.node, DispatchID: id, Epoch: epoch, RequestID: platform.NewID("req"),
	}, orchestration.Outcome{Result: orchestration.Result{Summary: "done"}}), orchestration.ErrConflict)
	assert.Equal(t, ended, r.dispatch(id))

	task, err := r.svc.GetTask(t.Context(), ended.TaskID)
	require.NoError(t, err)
	assert.Equal(t, orchestration.TaskCanceled, task.Status)
	assert.Zero(t, r.silences(id))
}
