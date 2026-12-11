package controlplane

import (
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// Scenario (issue #2576): a lost worker is told to the owner through the node alerts' path, naming the node, the
// Dispatch and its Task, the scope's live count, and the exact verified-scope kill to end the stop by hand.
func TestALostWorkerTellsTheMainChatHowToKillItsScope(t *testing.T) {
	t.Parallel()

	r := &diskAlertRecorder{mainChat: "chat_main"}
	tell := tellWorkerLost(r, r, slog.New(slog.DiscardHandler))

	tell(t.Context(), orchestration.WorkerLostAlert{
		NodeID: "nod_1", Node: "aioffice-app", DispatchID: "dsp_1", TaskID: "tsk_1",
		Task: "Add the /health handler", Processes: 9324,
	})

	require.Len(t, r.lines, 1)
	assert.Equal(t, "chat_main: Node aioffice-app lost the shim of a worker of Task Add the /health handler (tsk_1) "+
		"(Dispatch dsp_1) while 9324 processes of its cgroup scope are still alive. The Dispatch is not ended, failed "+
		"or retried: its stop happens only when the scope is proven empty. Kill the verified scope on that node with "+
		"`hypomnema-node cleanup kill-scope --yes dsp_1`.", r.lines[0])
	assert.Equal(t, []string{orchestration.DefaultBotID + " chat_main A worker is lost, and its stop is not proven"},
		r.cards)
}

// A Task the control plane cannot read leaves its id alone in the line, and never an empty name.
func TestALostWorkerWithoutItsTaskSpecNamesTheTaskID(t *testing.T) {
	t.Parallel()

	title, text := workerLostText(orchestration.WorkerLostAlert{
		Node: "n", DispatchID: "dsp_1", TaskID: "tsk_1", Processes: 2,
	})
	assert.Equal(t, "A worker is lost, and its stop is not proven", title)
	assert.Contains(t, text, "Task tsk_1 (Dispatch dsp_1) while 2 processes")
}
