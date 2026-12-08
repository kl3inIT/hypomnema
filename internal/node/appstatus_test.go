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
	status.run(t.Context(), func(err error) { t.Fatalf("unexpected warn: %v", err) })
}

// Scenario (issue #2385): a transient write or rename error warns once and does not stop appStatus.run from writing
// on subsequent ticks once the path is writable again.
func TestAppStatusRetriesAfterATransientWriteError(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		home := t.TempDir()
		status := newAppStatus(home, func() int { return 1 })

		// Block the target path with a directory so os.Rename fails transiently.
		target := filepath.Join(home, AppStatusFile)
		require.NoError(t, os.Mkdir(target, 0o700))

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		var warns []error

		done := make(chan struct{})
		go func() {
			defer close(done)
			status.run(ctx, func(err error) { warns = append(warns, err) })
		}()

		synctest.Wait()
		require.Len(t, warns, 1, "first failure warns once")

		// A second consecutive failure on the next tick does not spam warnings.
		time.Sleep(appStatusEvery)
		synctest.Wait()
		assert.Len(t, warns, 1, "repeated consecutive failure does not warn again")

		// Once the transient blocker is gone, the next tick writes the status file.
		require.NoError(t, os.Remove(target))
		time.Sleep(appStatusEvery)
		synctest.Wait()

		raw, err := os.ReadFile(target) //nolint:gosec // a file this test's node wrote
		require.NoError(t, err)

		var out AppStatus
		require.NoError(t, json.Unmarshal(raw, &out))
		assert.Equal(t, 1, out.Workers)

		cancel()
		<-done
	})
}
