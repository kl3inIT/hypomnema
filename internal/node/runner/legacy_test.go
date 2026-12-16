//go:build linux

package runner

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// Scenario (issue #2577, review of PR #2696): a run directory as node versions
// before shim.identity (2026-11-19, fd8f56042012) left it: shim.pid and a
// confirmed exit.json, no identity. Those workers ran before Dispatch scopes
// existed (2026-11-28, b33ddf892), outside any scope, and the old shim wrote
// exit.json once its direct child ended, while that child's children could
// live on in the worktree. Neither the Dispatch's named scope, empty or never
// made, nor the exit record proves them gone, so the directory is kept.
func TestALegacyRunDirectoryIsKeptWhateverItsNamedScopeSays(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		scope func(t *testing.T, scope string)
	}{
		{name: "named scope empty", scope: func(*testing.T, string) {}},
		{name: "named scope never made", scope: func(t *testing.T, scope string) {
			require.NoError(t, os.RemoveAll(scope))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			id := platform.NewID("dsp")
			scope := fakeScope(t, id, false)
			tc.scope(t, scope)
			home, err := filepath.EvalSymlinks(t.TempDir())
			require.NoError(t, err)
			sup := newTestSupervisor(t, &Supervisor{Home: home, scopes: &fakeScopes{dir: scope, heldVerified: true}})
			dir := sup.dir(id)
			require.NoError(t, os.MkdirAll(filepath.Join(dir, "tmp"), 0o750))
			require.NoError(t, os.WriteFile(filepath.Join(dir, shim.PIDFile), []byte(strconv.Itoa(424242)), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(dir, shim.ExitFile), []byte(`{"code":1}`), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(dir, shim.JournalFile), []byte("{}\n"), 0o600))

			assert.False(t, sup.Stopped(id, false))
			require.ErrorIs(t, sup.CheckStopped(id, false), diskguard.ErrStopUnproven)
			require.ErrorIs(t, sup.CleanTemp(t.Context(), id), diskguard.ErrStopUnproven)
			require.ErrorIs(t, sup.CleanRunDir(t.Context(), id), diskguard.ErrStopUnproven)
			assert.DirExists(t, filepath.Join(dir, "tmp"))
			assert.FileExists(t, filepath.Join(dir, shim.JournalFile))
		})
	}
}

// Scenario (issue #2577, the owner's decision of 2026-12-16): a legacy run directory whose shim.pid was written before
// this boot, by more than shim.BootMargin, holds no worker: a process of an earlier boot cannot be alive. Its stop is
// proven as another boot proves an identity's, it is freed, and its freeing logs the proof once. One written within
// the margin, or one that has shim.identity, is kept.
func TestALegacyRunDirectoryWrittenBeforeThisBootIsFreed(t *testing.T) {
	t.Parallel()

	boot := bootTime(t)
	for _, tc := range []struct {
		name     string
		written  time.Time
		identity bool
		freed    bool
	}{
		{name: "written before this boot", written: boot.Add(-2 * shim.BootMargin), freed: true},
		{name: "written within the margin", written: boot.Add(-shim.BootMargin / 2)},
		{name: "written in this boot", written: boot.Add(time.Minute)},
		{name: "written before this boot with an identity", written: boot.Add(-2 * shim.BootMargin), identity: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			id := platform.NewID("dsp")
			home, err := filepath.EvalSymlinks(t.TempDir())
			require.NoError(t, err)
			var logs bytes.Buffer
			sup := newTestSupervisor(t, &Supervisor{
				Home: home, scopes: &fakeScopes{dir: fakeScope(t, id, false), heldVerified: true},
				Logger: slog.New(slog.NewJSONHandler(&logs, nil)),
			})
			dir := sup.dir(id)
			require.NoError(t, os.MkdirAll(filepath.Join(dir, "tmp"), 0o750))
			pidFile := filepath.Join(dir, shim.PIDFile)
			require.NoError(t, os.WriteFile(pidFile, []byte(strconv.Itoa(424242)), 0o600))
			require.NoError(t, os.Chtimes(pidFile, tc.written, tc.written))
			if tc.identity {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "shim.identity"), []byte("{}"), 0o600))
			}

			if !tc.freed {
				require.ErrorIs(t, sup.CheckStopped(id, false), diskguard.ErrStopUnproven)
				require.ErrorIs(t, sup.CleanRunDir(t.Context(), id), diskguard.ErrStopUnproven)
				assert.FileExists(t, pidFile)
				assert.Empty(t, logs.String())

				return
			}
			require.NoError(t, sup.CheckStopped(id, false))
			require.NoError(t, sup.CleanTemp(diskguard.WithDryRun(t.Context()), id))
			assert.Empty(t, logs.String(), "a dry run frees nothing and logs nothing")
			require.NoError(t, sup.CleanTemp(t.Context(), id))
			assert.NoDirExists(t, filepath.Join(dir, "tmp"))
			require.NoError(t, sup.CleanRunDir(t.Context(), id))
			assert.NoFileExists(t, pidFile)
			assert.Equal(t, 2, strings.Count(logs.String(), `"event":"node.stop_proven_by_boot"`), logs.String())
			assert.Contains(t, logs.String(), shim.BootProof)
		})
	}
}

// bootTime is the machine's boot time, as /proc/stat's btime says it.
func bootTime(t *testing.T) time.Time {
	t.Helper()

	raw, err := os.ReadFile("/proc/stat")
	require.NoError(t, err)
	for line := range strings.SplitSeq(string(raw), "\n") {
		if value, ok := strings.CutPrefix(line, "btime "); ok {
			secs, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
			require.NoError(t, err)

			return time.Unix(secs, 0)
		}
	}
	t.Fatal("no btime in /proc/stat")

	return time.Time{}
}
