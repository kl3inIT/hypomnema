//go:build linux || darwin

package daemon_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/daemon"
	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/node/worktree"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...) //nolint:gosec // the test's own git commands
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
}

// Scenario: issue #2702. A canceled Task left half-done edits in its worktree and its Run finished. The node keeps
// the worktree while the Run ended less than the retention ago; after it, the node saves the changes as a patch
// under its home, removes the worktree and says in the cleanup record where the patch is.
func TestCleanupSavesAndRemovesADirtyWorktreeOfACanceledTask(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	if !diskguard.ScopeAvailable() {
		t.Skip("filesystem confinement is unavailable")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	home := filepath.Join(root, "node")
	src := filepath.Join(root, "origin", "owner", "app")
	require.NoError(t, os.MkdirAll(src, 0o700))
	gitIn(t, src, "init", "-q", "-b", "main")
	require.NoError(t, os.WriteFile(filepath.Join(src, "README.md"), []byte("app\n"), 0o600))
	gitIn(t, src, "add", "README.md")
	gitIn(t, src, "commit", "-q", "-m", "first")

	maker := worktree.Maker{Root: home, URL: filepath.ToSlash(filepath.Join(root, "origin")) + "/%s",
		Logger: slog.New(slog.DiscardHandler)}
	repo, err := worktree.SourceOf("github.com", "github", "owner/app", "")
	require.NoError(t, err)
	runID, taskID, dspID := platform.NewID("run"), platform.NewID("tsk"), platform.NewID("dsp")
	wtRoot := filepath.Join(home, "worktrees")
	wtPath := filepath.Join(wtRoot, runID, taskID)
	require.NoError(t, maker.Ensure(t.Context(), repo, "main", taskID, wtPath))
	require.NoError(t, os.WriteFile(filepath.Join(wtPath, "README.md"), []byte("half-done edit\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(wtPath, "notes.md"), []byte("untracked\n"), 0o600))

	db, err := statedb.Open(t.Context(), filepath.Join(root, "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })

	now := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	d := daemon.New(daemon.Config{
		WorktreeRoot: wtRoot,
		Maintenance: &daemon.Maintenance{
			NodeHome:      home,
			ShimRoot:      filepath.Join(home, "run"),
			Stopped:       func(string, bool) error { return nil },
			CleanWorktree: maker.Clean,
			DiscardWorktree: func(ctx context.Context, path string, stopped func() bool) (daemon.WorktreeSnapshot, error) {
				saved, err := maker.Discard(ctx, path, stopped)
				return daemon.WorktreeSnapshot{Path: saved.Path, Bytes: saved.Bytes, LeftOut: saved.LeftOut}, err
			},
			Now: func() time.Time { return now },
		},
	}, db, nil, slog.New(slog.DiscardHandler))

	wirePath := nodeproto.WorktreePath{RunID: runID, TaskID: taskID, Path: wtPath}
	pass := func(runEnded time.Time) daemon.CleanupReport {
		out, acks := make(chan nodeproto.Message, 1), make(chan nodeproto.CleanupAck, 1)
		var report daemon.CleanupReport
		done := make(chan error, 1)
		go func() {
			done <- d.CleanBatchForTest(t.Context(), out, acks, []nodeproto.WorktreePath{wirePath}, &report,
				map[string]struct{}{})
		}()
		var check nodeproto.CleanupCheck
		require.NoError(t, json.Unmarshal((<-out).Payload, &check))
		protected := []string{}
		acks <- nodeproto.CleanupAck{ID: check.ID, Protected: &protected, Worktrees: []nodeproto.CleanupWorktree{{
			WorktreePath: wirePath, HasRepo: true, Dispatches: []string{dspID}, Accepted: []string{dspID},
			TaskEnded: "canceled", RunEndedAt: runEnded.UnixMilli(),
		}}}
		require.NoError(t, <-done)
		return report
	}

	report := pass(now.Add(-time.Hour))
	assert.DirExists(t, wtPath, "a dirty worktree of a Run that ended an hour ago stays")
	assert.Equal(t, []daemon.ReportItem{{Class: daemon.ClassWorktree, ID: runID + "/" + taskID,
		Reason: daemon.KeepDirty}}, report.Kept)
	assert.Empty(t, report.Saved)

	report = pass(now.Add(-8 * 24 * time.Hour))
	assert.NoDirExists(t, wtPath, "a dirty worktree of a Run that ended 8 days ago is removed")
	assert.Empty(t, report.Kept)
	require.Len(t, report.Removed, 1)
	require.Len(t, report.Saved, 1)
	saved := report.Saved[0]
	assert.Equal(t, daemon.ClassWorktree, saved.Class)
	assert.Equal(t, runID+"/"+taskID, saved.ID)
	assert.Equal(t, "canceled", saved.TaskEnded)
	assert.Equal(t, worktree.SnapshotDir+"/"+runID+"/"+taskID+".patch", saved.Path)
	patch, err := os.ReadFile(filepath.Join(home, filepath.FromSlash(saved.Path))) //nolint:gosec // the test's own file
	require.NoError(t, err)
	assert.Equal(t, int64(len(patch)), saved.Bytes)
	assert.Contains(t, string(patch), "+half-done edit")
	assert.Contains(t, string(patch), "+untracked")
}

// Scenario: issue #2709. When a worktree turns clean between CleanWorktree (ErrDirty) and DiscardWorktree,
// DiscardWorktree removes it without writing a snapshot (empty Path), and the cleanup report records no SavedItem.
func TestCleanupSkipsEmptySavedSnapshot(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	home := filepath.Join(root, "node")
	wtRoot := filepath.Join(home, "worktrees")
	runID, taskID, dspID := platform.NewID("run"), platform.NewID("tsk"), platform.NewID("dsp")
	wtPath := filepath.Join(wtRoot, runID, taskID)
	require.NoError(t, os.MkdirAll(wtPath, 0o700))

	db, err := statedb.Open(t.Context(), filepath.Join(root, "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })

	now := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	d := daemon.New(daemon.Config{
		WorktreeRoot: wtRoot,
		Maintenance: &daemon.Maintenance{
			NodeHome: home,
			ShimRoot: filepath.Join(home, "run"),
			Stopped:  func(string, bool) error { return nil },
			CleanWorktree: func(context.Context, string, bool, func() bool) error {
				return diskguard.ErrDirty
			},
			DiscardWorktree: func(context.Context, string, func() bool) (daemon.WorktreeSnapshot, error) {
				return daemon.WorktreeSnapshot{}, nil
			},
			Now: func() time.Time { return now },
		},
	}, db, nil, slog.New(slog.DiscardHandler))

	wirePath := nodeproto.WorktreePath{RunID: runID, TaskID: taskID, Path: wtPath}
	out, acks := make(chan nodeproto.Message, 1), make(chan nodeproto.CleanupAck, 1)
	var report daemon.CleanupReport
	done := make(chan error, 1)
	go func() {
		done <- d.CleanBatchForTest(t.Context(), out, acks, []nodeproto.WorktreePath{wirePath}, &report,
			map[string]struct{}{})
	}()
	var check nodeproto.CleanupCheck
	require.NoError(t, json.Unmarshal((<-out).Payload, &check))
	protected := []string{}
	acks <- nodeproto.CleanupAck{ID: check.ID, Protected: &protected, Worktrees: []nodeproto.CleanupWorktree{{
		WorktreePath: wirePath, HasRepo: true, Dispatches: []string{dspID}, Accepted: []string{dspID},
		TaskEnded: "canceled", RunEndedAt: now.Add(-8 * 24 * time.Hour).UnixMilli(),
	}}}
	require.NoError(t, <-done)

	assert.Empty(t, report.Saved)
	require.Len(t, report.Removed, 1)
}
