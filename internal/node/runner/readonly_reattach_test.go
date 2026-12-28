package runner

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/bridge"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/node/worktree"
)

// Scenarios (issue #2988): the pre-turn snapshot of a reviewer's worktree timed out, so none was written, or the
// restore from it failed. The worktree is still not left on a detached HEAD, and no file's content is thrown away.
func TestReadOnlyWorktreeIsNotLeftDetached(t *testing.T) {
	t.Parallel()

	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}

	// scratch moves HEAD and the index to the PR's head and leaves the files at base, as a checkout in a copy of
	// the worktree does (issue #2702).
	scratch := func(t *testing.T, wt, _, prHead string) {
		t.Helper()

		dir := filepath.Join(t.TempDir(), "repo")
		copyTree(t, wt, dir)
		gitRun(t, dir, "checkout", "--quiet", prHead)
	}
	inPlace := func(t *testing.T, wt, _, prHead string) {
		t.Helper()

		gitRun(t, wt, "checkout", "--quiet", prHead)
	}
	edited := func(t *testing.T, wt, base, prHead string) {
		t.Helper()

		inPlace(t, wt, base, prHead)
		require.NoError(t, os.WriteFile(filepath.Join(wt, "a.txt"), []byte("edited\n"), 0o600))
	}

	noSnapshot := func(t *testing.T, path string) {
		t.Helper()

		require.NoError(t, os.Remove(path))
	}
	failedRestore := func(t *testing.T, path string) {
		t.Helper()

		require.NoError(t, os.WriteFile(path, []byte(`{"head_oid":"`+strings.Repeat("0", 40)+`"}`), 0o600))
	}

	tests := []struct {
		name            string
		drift           func(t *testing.T, wt, base, prHead string)
		snapshot        func(t *testing.T, path string)
		status, content string
	}{
		{name: "scratch checkout, no snapshot", drift: scratch, snapshot: noSnapshot, content: "base-a\n"},
		{name: "checkout in place, no snapshot", drift: inPlace, snapshot: noSnapshot, content: "base-a\n"},
		{name: "scratch checkout, restore failed", drift: scratch, snapshot: failedRestore, content: "base-a\n"},
		{
			name: "edit on a detached head, no snapshot", drift: edited, snapshot: noSnapshot,
			status: " M a.txt\n M b.txt\n D removed.txt\n?? added.txt\n", content: "edited\n",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			origin, baseSHA, prHeadSHA := setupReviewOriginRepo(t)
			g := newRig(t, "hang")
			g.sup.Worktrees = worktree.Maker{
				Root: filepath.Join(t.TempDir(), "wt-root"),
				URL:  filepath.ToSlash(origin) + "/%s.git",
			}

			d := reviewerDispatch(g.worktree, "dsp_rev_detach", "tsk_rev_detach", "reviewer", true)
			r := newReporter()
			require.NoError(t, g.sup.Start(t.Context(), g.rt, d, r))
			require.Eventually(t, func() bool { return r.startedCount() == 1 }, 20*time.Second, 20*time.Millisecond)

			gitRun(t, g.worktree, "fetch", "--quiet", "origin", "refs/pull/42/head")
			tc.drift(t, g.worktree, baseSHA, prHeadSHA)
			tc.snapshot(t, filepath.Join(g.sup.dir(d.ID), readOnlyHeadFile))

			require.NoError(t, bridge.Finish(bridge.Dir(g.sup.dir(d.ID)), bridge.Final{Summary: "Verdict: correct"}))
			require.NoError(t, shim.Send(t.Context(), g.sup.dir(d.ID), []byte(shim.CloseLine)))
			r.wait(t)

			assert.Equal(t, worktree.Branch("tsk_rev_detach"), gitRun(t, g.worktree, "symbolic-ref", "--short", "HEAD"))
			assert.Equal(t, baseSHA, gitRun(t, g.worktree, "rev-parse", "HEAD"))
			assert.Equal(t, tc.status, strings.ReplaceAll(gitStatusPorcelain(t, g.worktree), "\r\n", "\n"))
			got, err := os.ReadFile(filepath.Join(g.worktree, "a.txt"))
			require.NoError(t, err)
			assert.Equal(t, tc.content, strings.ReplaceAll(string(got), "\r\n", "\n"))
			require.Len(t, r.finished, 1)
		})
	}

	// The daemon can die, or release the worker, before any restore: the next review of the Task starts attached.
	t.Run("a worktree left detached is attached before the next review", func(t *testing.T) {
		t.Parallel()

		origin, baseSHA, prHeadSHA := setupReviewOriginRepo(t)
		g := newRig(t, "hang")
		g.sup.Worktrees = worktree.Maker{
			Root: filepath.Join(t.TempDir(), "wt-root"),
			URL:  filepath.ToSlash(origin) + "/%s.git",
		}

		run := func(id string, during func()) {
			d := reviewerDispatch(g.worktree, id, "tsk_rev_next", "reviewer", true)
			r := newReporter()
			require.NoError(t, g.sup.Start(t.Context(), g.rt, d, r))
			require.Eventually(t, func() bool { return r.startedCount() == 1 }, 20*time.Second, 20*time.Millisecond)
			during()
			require.NoError(t, bridge.Finish(bridge.Dir(g.sup.dir(d.ID)), bridge.Final{Summary: "Verdict: correct"}))
			require.NoError(t, shim.Send(t.Context(), g.sup.dir(d.ID), []byte(shim.CloseLine)))
			r.wait(t)
		}

		run("dsp_rev_first", func() {})
		gitRun(t, g.worktree, "fetch", "--quiet", "origin", "refs/pull/42/head")
		gitRun(t, g.worktree, "checkout", "--quiet", prHeadSHA)

		run("dsp_rev_second", func() {
			assert.Equal(t, worktree.Branch("tsk_rev_next"), gitRun(t, g.worktree, "symbolic-ref", "--short", "HEAD"))
			assert.Equal(t, baseSHA, gitRun(t, g.worktree, "rev-parse", "HEAD"))
		})
	})
}
