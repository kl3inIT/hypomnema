package e2e

import (
	"crypto/sha512"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/node/agentcli"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Scenario (issue #2364, acceptance 2): a node, on Windows as elsewhere, downloads its own copy of an agent CLI as
// the fleet names it, checked by its SHA-512, its --version and ACP's initialize, and a worker of that copy runs a Task
// to its end against the control plane the node joined with its token. The CLI is the scripted agy, published as one
// command file, as agy's Windows release is (cli_windows_x64.exe); no account or model is used.
func TestANodeRunsATaskWithTheAgentCLIItDownloaded(t *testing.T) {
	t.Parallel()

	fake, err := fakeAgyBinary()
	require.NoError(t, err)

	body, err := os.ReadFile(fake) //nolint:gosec // the test's own build
	require.NoError(t, err)

	releases := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/agy/1.5.23/cli_windows_x64.exe" {
			http.NotFound(w, r)

			return
		}

		_, _ = w.Write(body)
	}))
	t.Cleanup(releases.Close)

	sum := sha512.Sum512(body)
	home := shortSocketTempDir(t)

	m := &agentcli.Manager{Home: home, Client: releases.Client(), Free: func(string) (int64, error) {
		return 1 << 40, nil
	}}
	state := m.Install(t.Context(), nodeproto.Tool{
		Name: "agy", Version: "1.5.23", URL: releases.URL + "/agy/1.5.23/cli_windows_x64.exe",
		SHA512: hex.EncodeToString(sum[:]), Binary: "cli_windows_x64.exe", Size: int64(len(body)),
	})
	require.Equal(t, nodeproto.ToolState{Name: "agy", Version: "1.5.23"}, state)

	path, managed := agentcli.Current(home, "agy")
	require.True(t, managed)
	require.NotEqual(t, fake, path, "the worker runs the node's own copy")

	w := newAgyE2EWorldWith(t, home, path, "worker")
	task, dspID := w.startTask()

	require.Eventually(t, func() bool {
		got, err := w.svc.GetTask(t.Context(), task.ID)
		return err == nil && got.Status == orchestration.TaskSucceeded
	}, 30*time.Second, 25*time.Millisecond, "the worker of the downloaded CLI runs the Task to its end")

	d, err := w.svc.GetDispatch(t.Context(), dspID)
	require.NoError(t, err)
	assert.Equal(t, orchestration.DispatchSucceeded, d.Status)
}
