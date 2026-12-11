package clientcli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// Scenario (issue #2576): a Dispatch whose shim died while processes of its scope remain and whose stop is not proven
// says so in `tasks show` and `runs show`, with the scope's live count and the verified-scope kill; it is never shown
// as running or failed, and nothing ends it.
func TestTasksShowSaysAWorkerIsLostWithItsStopUnproven(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.login(t, bearertoken.Owner)

	objective := filepath.Join(t.TempDir(), "objective.md")
	require.NoError(t, os.WriteFile(objective, []byte("Add a health page."), 0o600))

	var run openapi.Run
	w.jsonCmd(t, &run, "", "runs", "create", "--repo", "kl3inIT/demo", "--objective-file", objective)

	var tasks openapi.TaskList
	w.jsonCmd(t, &tasks, `{"tasks": [{"ref": "api", "profile": "implementer", "spec": "add GET /health"}]}`,
		"tasks", "create", run.Id, "--file", "-")

	wk := startWorker(t, w)

	call := wk.next()
	call.WorkerLost, call.WorkerLostProcesses = true, 9324
	_, err := w.svc.Heartbeat(t.Context(), call)
	require.NoError(t, err)

	out, err := w.cmd(t, "tasks", "show", tasks.Data[0].Id)
	require.NoError(t, err)
	assert.Contains(t, out, "worker lost, stop not proven: 9324 processes of its scope are still alive")
	assert.Contains(t, out, "hypomnema-node cleanup kill-scope --yes "+wk.call.DispatchID)
	// The state itself says it, never running first (issue #2621).
	assert.Contains(t, out, "task "+tasks.Data[0].Id+" (worker lost, stop not proven)")
	assert.Contains(t, out, "latest dispatch "+wk.call.DispatchID+" on "+wk.call.NodeID+": worker lost, stop not proven\n")
	assert.NotContains(t, out, "running")

	out, err = w.cmd(t, "runs", "show", run.Id)
	require.NoError(t, err)
	assert.Contains(t, out, "    worker lost, stop not proven: 9324 processes of its scope are still alive")
	assert.Contains(t, out, "  "+tasks.Data[0].Id+"\tworker lost, stop not proven\t")
	assert.NotContains(t, out, "running")

	out, err = w.cmd(t, "tasks", "list")
	require.NoError(t, err)
	assert.Contains(t, out, tasks.Data[0].Id+"\tworker lost, stop not proven\t")

	// The stop is proven on the node: the next beat clears the state and the lines are gone.
	_, err = w.svc.Heartbeat(t.Context(), wk.next())
	require.NoError(t, err)

	out, err = w.cmd(t, "tasks", "show", tasks.Data[0].Id)
	require.NoError(t, err)
	assert.NotContains(t, out, "worker lost")
	assert.Contains(t, out, "task "+tasks.Data[0].Id+" (running)")
	assert.Equal(t, orchestration.DispatchRunning, w.svcDispatch(t, wk.call.DispatchID).Status)
}

// svcDispatch reads one Dispatch through the service, as the CLI's API does.
func (w *world) svcDispatch(t *testing.T, id string) orchestration.Dispatch {
	t.Helper()

	d, err := w.svc.GetDispatch(t.Context(), id)
	require.NoError(t, err)

	return d
}
