package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Scenario (issue #2363): the node the desktop app runs says in its home what the app's menu shows. Before its first
// hello it is not connected; then it is, with the workers it runs; an agent CLI whose install takes a while is said
// to install, then ready, and one that fails says why; a lost connection says why too.
func TestTheDesktopAppsNodeSaysHowItIs(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		home := t.TempDir()
		workers := 0
		status := newAppStatus(home, func() int { return workers })

		read := func() AppStatus {
			t.Helper()

			require.NoError(t, status.write())

			raw, err := os.ReadFile(filepath.Join(home, AppStatusFile)) //nolint:gosec // a file this test's node wrote
			require.NoError(t, err)

			var out AppStatus
			require.NoError(t, json.Unmarshal(raw, &out))

			return out
		}

		first := read()
		assert.Equal(t, os.Getpid(), first.PID)
		assert.False(t, first.Connected)
		assert.Empty(t, first.CLIs)

		status.connection(true, nil)

		workers = 2
		now := read()
		assert.True(t, now.Connected)
		assert.Equal(t, 2, now.Workers)

		release := make(chan struct{})
		slow := status.install(func(context.Context, nodeproto.Tool) nodeproto.ToolState {
			<-release

			return nodeproto.ToolState{Name: "omp", Version: "14.1.0"}
		})

		done := make(chan nodeproto.ToolState)
		go func() { done <- slow(t.Context(), nodeproto.Tool{Name: "omp", Version: "14.1.0"}) }()

		time.Sleep(installingAfter + time.Millisecond)
		synctest.Wait()
		assert.Equal(t, []AppCLI{{Name: "omp", State: CLIInstalling, Wanted: "14.1.0"}}, read().CLIs)

		close(release)
		assert.Equal(t, "14.1.0", (<-done).Version)

		failing := status.install(func(context.Context, nodeproto.Tool) nodeproto.ToolState {
			return nodeproto.ToolState{Name: "claude", Wanted: "2.1.340", Error: "status 503", Tries: 1}
		})
		failing(t.Context(), nodeproto.Tool{Name: "claude", Version: "2.1.340"})

		time.Sleep(installingAfter * 2)
		synctest.Wait()
		assert.Equal(t, []AppCLI{
			{Name: "claude", State: CLIFailed, Wanted: "2.1.340", Error: "status 503"},
			{Name: "omp", State: CLIReady, Version: "14.1.0"},
		}, read().CLIs, "an install that ended is never said to run")

		status.connection(false, errors.New("saying hello: connection refused"))
		lost := read()
		assert.False(t, lost.Connected)
		assert.Equal(t, "saying hello: connection refused", lost.Error)
	})
}

// Scenario: a node of a server writes no status: its appStatus is nil and every step of it does nothing.
func TestAServersNodeWritesNoAppStatus(t *testing.T) {
	t.Parallel()

	var status *appStatus

	status.connection(true, nil)
	install := status.install(func(context.Context, nodeproto.Tool) nodeproto.ToolState {
		return nodeproto.ToolState{Name: "omp", Version: "1"}
	})
	assert.Equal(t, "1", install(t.Context(), nodeproto.Tool{Name: "omp"}).Version)
	status.run(t.Context(), func(error) {})
}

// Scenario (issue #2365): on Windows a rename over the status file can be refused for a moment, as while another
// process holds it open without sharing its deletion. The node says so once and writes the file at its next turn,
// instead of no longer writing it for as long as it runs.
func TestTheDesktopAppsNodeWritesItsStatusAgainAfterAFailedWrite(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		home := t.TempDir()
		file := filepath.Join(home, AppStatusFile)
		// A folder where the file goes: the rename over it fails.
		require.NoError(t, os.MkdirAll(filepath.Join(file, "held"), 0o700))

		status := newAppStatus(home, func() int { return 0 })
		var warned []error

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})

		go func() {
			status.run(ctx, func(err error) { warned = append(warned, err) })
			close(done)
		}()

		synctest.Wait()
		require.NoError(t, os.RemoveAll(file))

		time.Sleep(appStatusEvery)
		synctest.Wait()
		cancel()
		<-done

		assert.Len(t, warned, 1, "the failure is said once")
		assert.FileExists(t, file, "the next turn writes the file")
	})
}
