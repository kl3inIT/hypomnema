//go:build linux || darwin

package runner

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/node/worktree"
)

// Scenario: issue #1472, section 1 (design test 4), end to end on the node, on temp folders only. A worker of an
// open Run commits in its Task's worktree and ends; its pull request merged at that commit, so the node removes
// the worktree (a node_modules folder goes with it) once the Supervisor says the Dispatch stopped. A follow-up on the
// same Task then starts: the Supervisor makes the worktree again from the Task's branch, with the earlier commit,
// and the follow-up's worker commits on top of it.
func TestAFollowUpWorksInAWorktreeRemovedAfterItsMerge(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	if !diskguard.ScopeAvailable() {
		t.Skip("filesystem confinement is unavailable")
	}

	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	origin := filepath.Join(dir, "origin")
	repo := filepath.Join(origin, "kl3inIT", "second-bite")
	require.NoError(t, os.MkdirAll(repo, 0o700))
	gitRun(t, repo, "init", "-q", "-b", "main")
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("node_modules/\n"), 0o600))
	gitRun(t, repo, "add", ".gitignore")
	gitRun(t, repo, "commit", "-q", "-m", "first")

	g := newRig(t, "commit")
	g.worktree = filepath.Join(dir, "node", "worktrees", "run_1", "tsk_1")
	g.sup.Worktrees = worktree.Maker{Root: filepath.Join(dir, "node"), URL: filepath.ToSlash(origin) + "/%s"}

	work := func(id string) {
		t.Helper()
		d := g.dispatch()
		d.ID, d.Offer.DispatchID = id, id
		d.Offer.Repo, d.Offer.RepoHost, d.Offer.RepoKind, d.Offer.Base = "kl3inIT/second-bite", "github.com", "github",
			"main"
		d.Offer.GitName, d.Offer.GitEmail = "octo", "1+octo@users.noreply.github.com"
		report := newReporter()
		require.NoError(t, g.sup.Start(t.Context(), g.rt, d, report))
		t.Cleanup(func() { _ = shim.KillRecorded(g.sup.dir(id)) })
		require.Eventually(t, func() bool { return report.startedCount() == 1 }, 20*time.Second, 20*time.Millisecond)
		failed, err := os.ReadFile(filepath.Join(g.worktree, "commit-failed.txt"))
		require.ErrorIs(t, err, os.ErrNotExist, "the worker's commit failed: %s", failed)
		g.sup.Stop(id)
		report.wait(t)
	}

	work("dsp_1")
	merged := gitRun(t, g.worktree, "rev-parse", "HEAD")
	require.NoError(t, os.MkdirAll(filepath.Join(g.worktree, "node_modules", "left-pad"), 0o700))

	// The fake CLI leaves a marker of the interrupt that stopped it; a real worker's tree has none.
	require.NoError(t, os.Remove(filepath.Join(g.worktree, "interrupted.txt")))
	require.Eventually(t, func() bool { return g.sup.Stopped("dsp_1", false) }, 20*time.Second, 20*time.Millisecond)
	require.NoError(t, g.sup.Worktrees.CleanMerged(t.Context(), g.worktree, merged,
		func() bool { return g.sup.Stopped("dsp_1", false) }))
	require.NoDirExists(t, g.worktree)

	work("dsp_2")

	assert.Equal(t, "hyp/tsk_1", gitRun(t, g.worktree, "rev-parse", "--abbrev-ref", "HEAD"))
	assert.Equal(t, merged, gitRun(t, g.worktree, "rev-parse", "HEAD~1"), "the follow-up starts from the merged commit")
	assert.Equal(t, "worker\nworker\nfirst", gitRun(t, g.worktree, "log", "--format=%s"))
}
