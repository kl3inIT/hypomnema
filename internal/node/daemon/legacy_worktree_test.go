//go:build linux

package daemon_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/daemon"
	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/runner"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// Scenario (issue #2577): a worktree whose accepted Dispatch has a legacy run directory, its shim.pid written long
// before this boot, is freed on the boot's proof, and its freeing logs that proof once, naming the worktree and the
// Dispatch. A dry run frees nothing and logs nothing.
func TestAWorktreeFreedByTheBootProofLogsIt(t *testing.T) {
	t.Parallel()

	for _, dry := range []bool{true, false} {
		t.Run("dry run "+strconv.FormatBool(dry), func(t *testing.T) {
			t.Parallel()
			root, err := filepath.EvalSymlinks(t.TempDir())
			require.NoError(t, err)

			runID, taskID, dspID := platform.NewID("run"), platform.NewID("tsk"), platform.NewID("dsp")
			wtRoot := filepath.Join(root, "worktrees")
			wtPath := filepath.Join(wtRoot, runID, taskID)
			require.NoError(t, os.MkdirAll(wtPath, 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(wtPath, "file.txt"), []byte("work"), 0o600))

			runDir := filepath.Join(root, "run", dspID)
			require.NoError(t, os.MkdirAll(runDir, 0o700))
			pidFile := filepath.Join(runDir, shim.PIDFile)
			require.NoError(t, os.WriteFile(pidFile, []byte("424242"), 0o600))
			long := time.Unix(365*24*3600, 0)
			require.NoError(t, os.Chtimes(pidFile, long, long))

			sup := &runner.Supervisor{
				Home:   root,
				Logger: slog.New(slog.DiscardHandler),
				Tagged: func(map[string]bool) map[string][]int { return nil },
			}
			db, err := statedb.Open(t.Context(), filepath.Join(root, "state.db"), time.Now)
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, db.Close()) })

			var logs bytes.Buffer
			d := daemon.New(daemon.Config{
				WorktreeRoot: wtRoot,
				Maintenance: &daemon.Maintenance{
					NodeHome: root,
					ShimRoot: filepath.Join(root, "run"),
					Stopped:  sup.CheckStopped,
					CleanWorktree: func(ctx context.Context, path string, _ bool, stopped func() bool) error {
						if !stopped() {
							return diskguard.ErrInUse
						}
						if diskguard.DryRun(ctx) {
							return nil
						}
						return os.RemoveAll(path)
					},
				},
			}, db, nil, slog.New(slog.NewJSONHandler(&logs, nil)))

			ctx := t.Context()
			if dry {
				ctx = diskguard.WithDryRun(ctx)
			}
			wirePath := nodeproto.WorktreePath{RunID: runID, TaskID: taskID, Path: wtPath}
			out, acks := make(chan nodeproto.Message, 1), make(chan nodeproto.CleanupAck, 1)
			report := daemon.CleanupReport{DryRun: dry}
			done := make(chan error, 1)
			go func() {
				done <- d.CleanBatchForTest(ctx, out, acks, []nodeproto.WorktreePath{wirePath}, &report,
					map[string]struct{}{})
			}()
			var check nodeproto.CleanupCheck
			require.NoError(t, json.Unmarshal((<-out).Payload, &check))
			protected := []string{}
			acks <- nodeproto.CleanupAck{ID: check.ID, Protected: &protected, Worktrees: []nodeproto.CleanupWorktree{{
				WorktreePath: wirePath, Dispatches: []string{dspID}, Accepted: []string{dspID},
			}}}
			require.NoError(t, <-done)

			if dry {
				assert.DirExists(t, wtPath)
				assert.NotContains(t, logs.String(), "node.stop_proven_by_boot")
				return
			}
			assert.NoDirExists(t, wtPath)
			assert.Equal(t, 1, strings.Count(logs.String(), `"event":"node.stop_proven_by_boot"`), logs.String())
			assert.Contains(t, logs.String(), shim.BootProof)
			assert.Contains(t, logs.String(), dspID)
			assert.Contains(t, logs.String(), wtPath)
		})
	}
}
