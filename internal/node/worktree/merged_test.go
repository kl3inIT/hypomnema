//go:build linux || darwin

package worktree

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
)

// mergedWorktree makes a Task's worktree of an open Run, on temp folders only: its branch has one commit of its
// own that ignores node_modules folders, .env and dist, as a repository does. It gives the worktree's path and its
// HEAD, the commit its pull request merged at.
func mergedWorktree(t *testing.T) (Maker, Source, string, string) {
	t.Helper()
	if !diskguard.ScopeAvailable() {
		t.Skip("filesystem confinement is unavailable")
	}
	m, repo, path, _ := declaring(t, "scripts: {}\n")
	require.NoError(t, m.Ensure(t.Context(), repo, "main", "tsk_1", path))
	require.NoError(t, os.WriteFile(filepath.Join(path, ".gitignore"), []byte("node_modules/\n.env\ndist/\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(path, "login.go"), []byte("package login\n"), 0o600))
	run(t, path, "add", ".gitignore", "login.go")
	run(t, path, "commit", "-q", "-m", "login")
	return m, repo, path, run(t, path, "rev-parse", "HEAD")
}

func always() bool { return true }

// Scenario: issue #1472, section 1 (design test 3). An open Run's worktree whose pull request merged, squash and
// rebase included, at the worktree's HEAD goes when it is clean, or when its only ignored content is node_modules
// folders, at the top or nested. Its branch stays.
func TestCleanMergedRemovesAWorktreeAtTheMergedHead(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(t *testing.T, path string){
		"clean": func(*testing.T, string) {},
		"node_modules": func(t *testing.T, path string) {
			require.NoError(t, os.MkdirAll(filepath.Join(path, "node_modules", "left-pad"), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(path, "node_modules", "left-pad", "index.js"), nil, 0o600))
		},
		"nested node_modules": func(t *testing.T, path string) {
			require.NoError(t, os.MkdirAll(filepath.Join(path, "web", "node_modules", ".pnpm"), 0o700))
			require.NoError(t, os.MkdirAll(filepath.Join(path, "node_modules"), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(path, "node_modules", "x"), nil, 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(path, "web", "node_modules", ".pnpm", "x"), nil, 0o600))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, _, path, head := mergedWorktree(t)
			prepare(t, path)
			common := strings.TrimSpace(run(t, path, "rev-parse", "--path-format=absolute", "--git-common-dir"))

			require.NoError(t, m.CleanMerged(t.Context(), path, head, always))

			assert.NoDirExists(t, path)
			assert.Equal(t, head, run(t, common, "rev-parse", "refs/heads/hyp/tsk_1"), "the Task's branch stays")
		})
	}
}

// Scenario: issue #1472, section 1 (design test 3). An open Run's worktree is kept, with the reason, when anything
// but node_modules folders could be lost or anything is not known: a tracked edit, an untracked file, a hidden
// index entry, an ignored file or folder (.env, dist), a file named node_modules, a HEAD that is not the merged
// head, a merged head that is not a commit id, or a worker still inside. A dry run of a removable one keeps it too.
func TestCleanMergedKeepsAWorktreeThatCouldLoseWork(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name    string
		prepare func(t *testing.T, path, head string) (string, func() bool)
		want    error
	}{
		{"tracked edit", func(t *testing.T, path, head string) (string, func() bool) {
			require.NoError(t, os.WriteFile(filepath.Join(path, "login.go"), []byte("package changed\n"), 0o600))
			return head, always
		}, diskguard.ErrDirty},
		{"untracked file", func(t *testing.T, path, head string) (string, func() bool) {
			require.NoError(t, os.WriteFile(filepath.Join(path, "notes.md"), nil, 0o600))
			return head, always
		}, diskguard.ErrDirty},
		{"hidden index entry", func(t *testing.T, path, head string) (string, func() bool) {
			run(t, path, "update-index", "--skip-worktree", "login.go")
			require.NoError(t, os.WriteFile(filepath.Join(path, "login.go"), []byte("package hidden\n"), 0o600))
			return head, always
		}, diskguard.ErrDirty},
		{"ignored .env", func(t *testing.T, path, head string) (string, func() bool) {
			require.NoError(t, os.WriteFile(filepath.Join(path, ".env"), []byte("TOKEN=x\n"), 0o600))
			return head, always
		}, diskguard.ErrIgnoredFiles},
		{"ignored dist next to node_modules", func(t *testing.T, path, head string) (string, func() bool) {
			require.NoError(t, os.MkdirAll(filepath.Join(path, "node_modules"), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(path, "node_modules", "x"), nil, 0o600))
			require.NoError(t, os.MkdirAll(filepath.Join(path, "web", "dist"), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(path, "web", "dist", "app.js"), nil, 0o600))
			return head, always
		}, diskguard.ErrIgnoredFiles},
		{"a file named node_modules", func(t *testing.T, path, head string) (string, func() bool) {
			require.NoError(t, os.MkdirAll(filepath.Join(path, "pkg"), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(path, "pkg", ".gitignore"), []byte("node_modules\n"), 0o600))
			run(t, path, "add", "pkg/.gitignore")
			run(t, path, "commit", "-q", "-m", "pkg")
			require.NoError(t, os.WriteFile(filepath.Join(path, "pkg", "node_modules"), nil, 0o600))
			return run(t, path, "rev-parse", "HEAD"), always
		}, diskguard.ErrIgnoredFiles},
		{"HEAD is not the merged head", func(t *testing.T, path, _ string) (string, func() bool) {
			return run(t, path, "rev-parse", "HEAD~1"), always
		}, diskguard.ErrHeadDiffers},
		{"a commit made after the merge", func(t *testing.T, path, head string) (string, func() bool) {
			run(t, path, "commit", "-q", "--allow-empty", "-m", "after the merge")
			return head, always
		}, diskguard.ErrHeadDiffers},
		{"merged head unknown", func(*testing.T, string, string) (string, func() bool) {
			return "", always
		}, diskguard.ErrHeadDiffers},
		{"merged head not a commit id", func(_ *testing.T, _, head string) (string, func() bool) {
			return strings.ToUpper(head), always
		}, diskguard.ErrHeadDiffers},
		{"a worker inside", func(_ *testing.T, _, head string) (string, func() bool) {
			return head, func() bool { return false }
		}, diskguard.ErrInUse},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			m, _, path, head := mergedWorktree(t)
			merged, stopped := scenario.prepare(t, path, head)

			err := m.CleanMerged(t.Context(), path, merged, stopped)

			require.ErrorIs(t, err, scenario.want)
			assert.FileExists(t, filepath.Join(path, ".git"))
			assert.FileExists(t, filepath.Join(path, "login.go"))
		})
	}

	t.Run("dry run", func(t *testing.T) {
		t.Parallel()
		m, _, path, head := mergedWorktree(t)

		require.NoError(t, m.CleanMerged(diskguard.WithDryRun(t.Context()), path, head, always))

		assert.FileExists(t, filepath.Join(path, ".git"))
	})
}

// Scenario: issue #1472, section 1 (design test 3). An ignored file made after the first checks passed, just before
// Git removes the worktree, keeps it: the checks run again under the mirror's lock, right before the removal.
func TestCleanMergedKeepsAnIgnoredFileMadeJustBeforeTheRemoval(t *testing.T) {
	t.Parallel()
	m, _, path, head := mergedWorktree(t)
	calls := 0
	stopped := func() bool {
		calls++
		// The second look is the one after the first status checks; the next is under the mirror's lock.
		if calls == 2 {
			require.NoError(t, os.WriteFile(filepath.Join(path, ".env"), []byte("TOKEN=x\n"), 0o600))
		}
		return true
	}

	err := m.CleanMerged(t.Context(), path, head, stopped)

	require.ErrorIs(t, err, diskguard.ErrIgnoredFiles)
	assert.FileExists(t, filepath.Join(path, ".env"))
	assert.FileExists(t, filepath.Join(path, ".git"))
}

// Scenario: issue #1472, section 1 (design test 4). A removed worktree is made again by the next Ensure, from the
// Task's branch, with its commits; its run folder may have gone with it.
func TestEnsureRebuildsAWorktreeRemovedAfterItsMerge(t *testing.T) {
	t.Parallel()
	m, repo, path, head := mergedWorktree(t)
	require.NoError(t, m.CleanMerged(t.Context(), path, head, always))
	require.NoError(t, os.Remove(filepath.Dir(path)))

	require.NoError(t, m.Ensure(t.Context(), repo, "main", "tsk_1", path))

	assert.Equal(t, head, run(t, path, "rev-parse", "HEAD"))
	assert.Equal(t, "hyp/tsk_1", run(t, path, "rev-parse", "--abbrev-ref", "HEAD"))
	assert.FileExists(t, filepath.Join(path, "login.go"))
	assert.Empty(t, run(t, path, "status", "--porcelain", "--untracked-files=all"))
}
