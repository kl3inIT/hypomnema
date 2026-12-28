package runner

import (
	"io"
	"io/fs"
	"log/slog"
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
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/node/worktree"
)

// TestReviewerScratchCopyCheckoutLeavesWorktreeCleanAfterEnd reproduces issue #2702 part 2:
// a reviewer copies its linked worktree (whose .git is a gitdir pointer file) into a scratch directory
// and runs `git checkout <pr-head>` there. Because the copied .git file still points at the real worktree's
// gitdir, the checkout in the scratch copy moves the real worktree's HEAD and index to <pr-head> while its
// files stay at <base>, making every changed file appear modified. After the reviewer Dispatch ends, the
// node must restore HEAD, branch, index, and working tree to their pre-turn state.
func TestReviewerScratchCopyCheckoutLeavesWorktreeCleanAfterEnd(t *testing.T) {
	t.Parallel()

	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}

	origin, baseSHA, prHeadSHA := setupReviewOriginRepo(t)
	g := newRig(t, "hang")
	// The node's warnings say which step of the restore failed (issue #2988).
	g.sup.Logger = slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelWarn}))
	g.sup.Worktrees = worktree.Maker{
		Root: filepath.Join(t.TempDir(), "wt-root"),
		URL:  filepath.ToSlash(origin) + "/%s.git",
	}

	d := reviewerDispatch(g.worktree, "dsp_rev_cp", "tsk_rev_cp", "reviewer", true)
	r := newReporter()
	require.NoError(t, g.sup.Start(t.Context(), g.rt, d, r))
	require.Eventually(t, func() bool { return r.startedCount() == 1 }, 20*time.Second, 20*time.Millisecond)

	// Verify the node created a linked worktree whose .git is a regular gitdir pointer file.
	dotGitInfo, err := os.Stat(filepath.Join(g.worktree, ".git"))
	require.NoError(t, err)
	require.False(t, dotGitInfo.IsDir(), "linked worktree .git must be a pointer file")
	dotGitRaw, err := os.ReadFile(filepath.Join(g.worktree, ".git"))
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(string(dotGitRaw), "gitdir:"), "expected gitdir pointer, got %q", string(dotGitRaw))

	// Reproduce the exact sequence from issue #2702 part 2:
	// fetch PR head, checkout in place, checkout base detached, copy worktree to scratch, checkout PR head in scratch.
	gitRun(t, g.worktree, "fetch", "origin", "refs/pull/42/head:pr-head")
	gitRun(t, g.worktree, "checkout", "pr-head", "--quiet")
	gitRun(t, g.worktree, "checkout", baseSHA, "--quiet")

	scratch := filepath.Join(t.TempDir(), "pr-scratch", "repo")
	copyTree(t, g.worktree, scratch)
	gitRun(t, scratch, "checkout", prHeadSHA, "--quiet")
	require.NoError(t, os.RemoveAll(scratch))

	// Confirm the reproduction: the checkout in scratch moved the real worktree's HEAD to prHeadSHA
	// while leaving its working-tree files at baseSHA, so git status reports all 4 changed files as dirty.
	assert.Equal(t, prHeadSHA, gitRun(t, g.worktree, "rev-parse", "HEAD"))
	dirtyBeforeEnd := gitStatusPorcelain(t, g.worktree)
	require.NotEmpty(t, dirtyBeforeEnd, "scratch copy checkout must make the linked worktree appear dirty")
	assert.Len(t, strings.Split(strings.TrimRight(dirtyBeforeEnd, "\r\n"), "\n"), 4)

	// Finish the reviewer cleanly.
	require.NoError(t, bridge.Finish(bridge.Dir(g.sup.dir(d.ID)), bridge.Final{
		Summary: "Verdict: correct\nHead: " + prHeadSHA + "\nEvidence: test-verified",
	}))
	require.NoError(t, shim.Send(t.Context(), g.sup.dir(d.ID), []byte(shim.CloseLine)))
	r.wait(t)

	// After the reviewer Dispatch ends, the node must have restored the worktree to its pre-turn state.
	assert.Equal(t, worktree.Branch("tsk_rev_cp"), gitRun(t, g.worktree, "symbolic-ref", "--short", "HEAD"))
	assert.Equal(t, baseSHA, gitRun(t, g.worktree, "rev-parse", "HEAD"))
	assert.Empty(t, gitStatusPorcelain(t, g.worktree), "reviewer worktree must be clean after Dispatch ends")

	gotA, err := os.ReadFile(filepath.Join(g.worktree, "a.txt"))
	require.NoError(t, err)
	assert.Equal(t, "base-a\n", strings.ReplaceAll(string(gotA), "\r\n", "\n"))
	_, err = os.Stat(filepath.Join(g.worktree, "removed.txt"))
	require.NoError(t, err, "base file must be present")
	_, err = os.Stat(filepath.Join(g.worktree, "added.txt"))
	assert.True(t, os.IsNotExist(err), "PR-only file must not remain")

	require.Len(t, r.finished, 1)
	if r.finished[0].Checkpoint != nil {
		assert.Equal(t, baseSHA, r.finished[0].Checkpoint.HeadOID)
	}
}

func TestReadOnlyWorktreeRestoreCases(t *testing.T) {
	t.Parallel()

	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}

	t.Run("restores direct edits, commits, untracked files, and nested repos for reviewer", func(t *testing.T) {
		t.Parallel()

		origin, baseSHA, _ := setupReviewOriginRepo(t)
		g := newRig(t, "hang")
		g.sup.Worktrees = worktree.Maker{
			Root: filepath.Join(t.TempDir(), "wt-root"),
			URL:  filepath.ToSlash(origin) + "/%s.git",
		}

		d := reviewerDispatch(g.worktree, "dsp_rev_edit", "tsk_rev_edit", "reviewer", true)
		r := newReporter()
		require.NoError(t, g.sup.Start(t.Context(), g.rt, d, r))
		require.Eventually(t, func() bool { return r.startedCount() == 1 }, 20*time.Second, 20*time.Millisecond)

		// Direct tracked edit + new commit on the task branch + untracked file + nested git repo.
		require.NoError(t, os.WriteFile(filepath.Join(g.worktree, "a.txt"), []byte("edited\n"), 0o600))
		gitRun(t, g.worktree, "add", "a.txt")
		gitRun(t, g.worktree, "commit", "-q", "-m", "stray reviewer commit")
		require.NoError(t, os.WriteFile(filepath.Join(g.worktree, "stray.txt"), []byte("untracked\n"), 0o600))
		nested := filepath.Join(g.worktree, "nested-repo")
		require.NoError(t, os.MkdirAll(nested, 0o700))
		gitRun(t, nested, "init", "-q", "-b", "main")
		require.NoError(t, os.WriteFile(filepath.Join(nested, "x.txt"), []byte("x\n"), 0o600))

		require.NoError(t, bridge.Finish(bridge.Dir(g.sup.dir(d.ID)), bridge.Final{Summary: "Verdict: correct"}))
		require.NoError(t, shim.Send(t.Context(), g.sup.dir(d.ID), []byte(shim.CloseLine)))
		r.wait(t)

		assert.Equal(t, worktree.Branch("tsk_rev_edit"), gitRun(t, g.worktree, "symbolic-ref", "--short", "HEAD"))
		assert.Equal(t, baseSHA, gitRun(t, g.worktree, "rev-parse", "HEAD"))
		assert.Empty(t, gitStatusPorcelain(t, g.worktree))
		_, err := os.Stat(nested)
		assert.True(t, os.IsNotExist(err), "nested untracked repo must be cleaned")
	})

	t.Run("restores adopted reviewer worktree after daemon restart", func(t *testing.T) {
		t.Parallel()

		origin, baseSHA, prHeadSHA := setupReviewOriginRepo(t)
		wtRoot := filepath.Join(t.TempDir(), "wt-root")
		originURL := filepath.ToSlash(origin) + "/%s.git"
		g := newRig(t, "hang")
		g.sup.Worktrees = worktree.Maker{Root: wtRoot, URL: originURL}

		d := reviewerDispatch(g.worktree, "dsp_rev_adopt", "tsk_rev_adopt", "reviewer", true)
		first := newReporter()
		require.NoError(t, g.sup.Start(t.Context(), g.rt, d, first))
		require.Eventually(t, func() bool { return first.startedCount() == 1 }, 20*time.Second, 20*time.Millisecond)

		// Detach HEAD and dirty the worktree while running.
		gitRun(t, g.worktree, "fetch", "origin", "refs/pull/42/head:pr-head")
		gitRun(t, g.worktree, "checkout", prHeadSHA, "--quiet")
		require.NoError(t, os.WriteFile(filepath.Join(g.worktree, "a.txt"), []byte("dirty\n"), 0o600))

		// Simulate daemon restart and adoption.
		w := g.sup.drop(d.ID)
		w.cancel()
		waitDone(t, w.done, 20*time.Second, "first reader to stop")

		sup2 := newTestSupervisor(t, &Supervisor{
			Home:      g.sup.Home,
			Exe:       g.sup.Exe,
			Logger:    g.sup.Logger,
			Worktrees: worktree.Maker{Root: wtRoot, URL: originURL},
		})
		second := newReporter()
		d.StartQueued = true
		require.NoError(t, sup2.Adopt(t.Context(), &fake{exe: g.rt.exe, mode: g.rt.mode}, d, second))

		require.NoError(t, bridge.Finish(bridge.Dir(sup2.dir(d.ID)), bridge.Final{Summary: "Verdict: correct"}))
		require.NoError(t, shim.Send(t.Context(), sup2.dir(d.ID), []byte(shim.CloseLine)))
		second.wait(t)

		assert.Equal(t, worktree.Branch("tsk_rev_adopt"), gitRun(t, g.worktree, "symbolic-ref", "--short", "HEAD"))
		assert.Equal(t, baseSHA, gitRun(t, g.worktree, "rev-parse", "HEAD"))
		assert.Empty(t, gitStatusPorcelain(t, g.worktree))
	})

	t.Run("does not revert implementer worktree edits", func(t *testing.T) {
		t.Parallel()

		origin, _, _ := setupReviewOriginRepo(t)
		g := newRig(t, "hang")
		g.sup.Worktrees = worktree.Maker{
			Root: filepath.Join(t.TempDir(), "wt-root"),
			URL:  filepath.ToSlash(origin) + "/%s.git",
		}

		d := reviewerDispatch(g.worktree, "dsp_impl", "tsk_impl", "implementer", true)
		r := newReporter()
		require.NoError(t, g.sup.Start(t.Context(), g.rt, d, r))
		require.Eventually(t, func() bool { return r.startedCount() == 1 }, 20*time.Second, 20*time.Millisecond)

		require.NoError(t, os.WriteFile(filepath.Join(g.worktree, "a.txt"), []byte("implementer-edit\n"), 0o600))

		require.NoError(t, bridge.Finish(bridge.Dir(g.sup.dir(d.ID)), bridge.Final{Summary: "done"}))
		require.NoError(t, shim.Send(t.Context(), g.sup.dir(d.ID), []byte(shim.CloseLine)))
		r.wait(t)

		gotA, err := os.ReadFile(filepath.Join(g.worktree, "a.txt"))
		require.NoError(t, err)
		assert.Equal(t, "implementer-edit\n", string(gotA))
		assert.NotEmpty(t, gitStatusPorcelain(t, g.worktree))
	})

	t.Run("preserves repository setup output when reviewer leaves worktree unchanged or mutates it", func(t *testing.T) {
		t.Parallel()

		origin, baseSHA, prHeadSHA := setupReviewOriginRepoWithFiles(t, map[string]string{
			"hypomnema.yaml": "scripts:\n  setup: |\n    test -n \"$HYPOMNEMA_WORKTREE_PATH\" && echo ran >> setup.log\n",
		})
		g := newRig(t, "hang")
		g.sup.Worktrees = worktree.Maker{
			Root: filepath.Join(t.TempDir(), "wt-root"),
			URL:  filepath.ToSlash(origin) + "/%s.git",
		}

		// First reviewer turn does not touch the worktree: setup.log must remain untouched.
		d1 := reviewerDispatch(g.worktree, "dsp_rev_setup_clean", "tsk_rev_setup", "reviewer", true)
		r1 := newReporter()
		require.NoError(t, g.sup.Start(t.Context(), g.rt, d1, r1))
		require.Eventually(t, func() bool { return r1.startedCount() == 1 }, 20*time.Second, 20*time.Millisecond)

		setupLogPath := filepath.Join(g.worktree, "setup.log")
		gotBefore, err := os.ReadFile(filepath.Join(g.worktree, "setup.log"))
		require.NoError(t, err, "scripts.setup must have created setup.log before reviewer started")
		assert.Equal(t, "ran\n", strings.ReplaceAll(string(gotBefore), "\r\n", "\n"))

		require.NoError(t, bridge.Finish(bridge.Dir(g.sup.dir(d1.ID)), bridge.Final{Summary: "Verdict: correct"}))
		require.NoError(t, shim.Send(t.Context(), g.sup.dir(d1.ID), []byte(shim.CloseLine)))
		r1.wait(t)

		gotAfterClean, err := os.ReadFile(filepath.Join(g.worktree, "setup.log"))
		require.NoError(t, err, "clean reviewer turn must preserve setup.log")
		assert.Equal(t, "ran\n", strings.ReplaceAll(string(gotAfterClean), "\r\n", "\n"))
		assert.Equal(t, "?? setup.log\n", strings.ReplaceAll(gitStatusPorcelain(t, g.worktree), "\r\n", "\n"))

		// Second reviewer turn reuses the worktree (setup does not rerun), mutates HEAD/files, corrupts setup.log,
		// and adds a stray file: restore must undo reviewer changes while preserving setup.log's pre-turn content.
		d2 := reviewerDispatch(g.worktree, "dsp_rev_setup_dirty", "tsk_rev_setup", "reviewer", true)
		r2 := newReporter()
		require.NoError(t, g.sup.Start(t.Context(), g.rt, d2, r2))
		require.Eventually(t, func() bool { return r2.startedCount() == 1 }, 20*time.Second, 20*time.Millisecond)

		gitRun(t, g.worktree, "fetch", "origin", "refs/pull/42/head:pr-head")
		gitRun(t, g.worktree, "checkout", prHeadSHA, "--quiet")
		require.NoError(t, os.WriteFile(setupLogPath, []byte("corrupted-by-reviewer\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(g.worktree, "stray.txt"), []byte("stray\n"), 0o600))

		require.NoError(t, bridge.Finish(bridge.Dir(g.sup.dir(d2.ID)), bridge.Final{Summary: "Verdict: correct"}))
		require.NoError(t, shim.Send(t.Context(), g.sup.dir(d2.ID), []byte(shim.CloseLine)))
		r2.wait(t)

		assert.Equal(t, worktree.Branch("tsk_rev_setup"), gitRun(t, g.worktree, "symbolic-ref", "--short", "HEAD"))
		assert.Equal(t, baseSHA, gitRun(t, g.worktree, "rev-parse", "HEAD"))
		gotAfterDirty, err := os.ReadFile(filepath.Join(g.worktree, "setup.log"))
		require.NoError(t, err, "mutated reviewer restore must preserve pre-turn setup.log")
		assert.Equal(t, "ran\n", strings.ReplaceAll(string(gotAfterDirty), "\r\n", "\n"))
		_, err = os.Stat(filepath.Join(g.worktree, "stray.txt"))
		assert.True(t, os.IsNotExist(err), "stray reviewer file must be removed")
		assert.Equal(t, "?? setup.log\n", strings.ReplaceAll(gitStatusPorcelain(t, g.worktree), "\r\n", "\n"))
	})
}

func reviewerDispatch(wt, dispatchID, taskID, profile string, roleRouted bool) statedb.Dispatch {
	d := offered()
	d.ID = dispatchID
	d.Offer.DispatchID = dispatchID
	d.Offer.TaskID = taskID
	d.Offer.Profile = profile
	d.Offer.RoleRouted = roleRouted
	d.Offer.Repo = "acme/widgets"
	d.Offer.RepoHost = "github.com"
	d.Offer.RepoKind = "github"
	d.Offer.Base = "main"
	d.Offer.Worktree = wt

	return d
}

// setupReviewOriginRepo creates a bare origin repository with a base commit on main and a PR commit
// on refs/pull/42/head that modifies two files, deletes one, and adds one.
func setupReviewOriginRepo(t *testing.T) (originRoot, baseSHA, prHeadSHA string) {
	t.Helper()

	return setupReviewOriginRepoWithFiles(t, nil)
}

func setupReviewOriginRepoWithFiles(
	t *testing.T, extraBaseFiles map[string]string,
) (originRoot, baseSHA, prHeadSHA string) {
	t.Helper()

	originRoot = t.TempDir()
	bare := filepath.Join(originRoot, "acme", "widgets.git")
	require.NoError(t, os.MkdirAll(filepath.Dir(bare), 0o700))
	gitRun(t, originRoot, "init", "--bare", "-q", bare)

	seed := filepath.Join(t.TempDir(), "seed")
	require.NoError(t, os.MkdirAll(seed, 0o700))
	gitRun(t, seed, "init", "-q", "-b", "main")
	require.NoError(t, os.WriteFile(filepath.Join(seed, "a.txt"), []byte("base-a\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(seed, "b.txt"), []byte("base-b\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(seed, "removed.txt"), []byte("base-removed\n"), 0o600))
	for name, content := range extraBaseFiles {
		require.NoError(t, os.WriteFile(filepath.Join(seed, name), []byte(content), 0o600))
	}
	gitRun(t, seed, "add", ".")
	gitRun(t, seed, "commit", "-q", "-m", "base")
	baseSHA = gitRun(t, seed, "rev-parse", "HEAD")
	gitRun(t, seed, "remote", "add", "origin", bare)
	gitRun(t, seed, "push", "-q", "origin", "main")

	gitRun(t, seed, "checkout", "-q", "-b", "feature")
	require.NoError(t, os.WriteFile(filepath.Join(seed, "a.txt"), []byte("pr-a\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(seed, "b.txt"), []byte("pr-b\n"), 0o600))
	require.NoError(t, os.Remove(filepath.Join(seed, "removed.txt")))
	require.NoError(t, os.WriteFile(filepath.Join(seed, "added.txt"), []byte("pr-added\n"), 0o600))
	gitRun(t, seed, "add", "-A")
	gitRun(t, seed, "commit", "-q", "-m", "pr changes")
	prHeadSHA = gitRun(t, seed, "rev-parse", "HEAD")
	gitRun(t, seed, "push", "-q", "origin", "HEAD:refs/pull/42/head")

	return originRoot, baseSHA, prHeadSHA
}

func gitStatusPorcelain(t *testing.T, dir string) string {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), "git", "status", "--porcelain=v1")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git status failed: %s", string(out))

	return string(out)
}

// copyTree copies src to dst recursively, preserving regular files including a linked worktree's .git file
// (matching `cp -a . "$SCRATCH/repo"` on Unix while remaining portable across OSes).
func copyTree(t *testing.T, src, dst string) {
	t.Helper()

	require.NoError(t, os.MkdirAll(dst, 0o700))
	srcRoot, err := os.OpenRoot(src)
	require.NoError(t, err)
	defer func() { _ = srcRoot.Close() }()

	dstRoot, err := os.OpenRoot(dst)
	require.NoError(t, err)
	defer func() { _ = dstRoot.Close() }()

	require.NoError(t, filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil || rel == "." {
			return err
		}
		if d.IsDir() {
			return dstRoot.Mkdir(rel, 0o700)
		}
		in, err := srcRoot.Open(rel)
		if err != nil {
			return err
		}
		defer func() { _ = in.Close() }()

		out, err := dstRoot.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			_ = out.Close()
			return err
		}
		return out.Close()
	}))
}
