package daemon

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Scenario (issue #2576): the lease heartbeat says a worker lost its shim with the live count of its verified scope,
// so the control plane can show "worker lost, stop not proven" and tell the owner once. A heartbeat with nothing to
// say carries no payload, as a node of an earlier release sends, so an older control plane reads it unchanged.
func TestHeartbeatSaysAWorkerLostItsShimWithItsProcessCount(t *testing.T) {
	t.Parallel()

	var beat nodeproto.DispatchHeartbeat
	require.NoError(t, json.Unmarshal(heartbeatPayload("dsp_1", false, nil, fakeLost{lost: true, processes: 9324}), &beat))
	assert.True(t, beat.WorkerLost)
	assert.Equal(t, 9324, beat.WorkerLostProcesses)

	assert.Nil(t, heartbeatPayload("dsp_1", false, nil, fakeLost{}), "a worker that is not lost adds no payload")
	assert.Nil(t, heartbeatPayload("dsp_1", false, nil, nil), "a runner that cannot say adds no payload")

	require.NoError(t, json.Unmarshal(
		heartbeatPayload("dsp_1", false, fakeBackground{}, fakeLost{lost: true, processes: 2}), &beat))
	assert.True(t, beat.BackgroundWork)
	assert.True(t, beat.WorkerLost)
	assert.Equal(t, 2, beat.WorkerLostProcesses)
}

type fakeLost struct {
	lost      bool
	processes int
}

func (f fakeLost) WorkerLost(string) (bool, int, bool) { return f.lost, f.processes, true }

type fakeBackground struct{}

func (fakeBackground) WorkingInBackground(string) bool { return true }
