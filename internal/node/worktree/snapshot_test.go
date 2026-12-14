//go:build linux || darwin

package worktree

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
)

// Scenario: issue #2702. A canceled Task left a worktree with an edited file, a deleted one, a new file, an
// ignored build output, an untracked file over 10 MiB and an untracked directory of 200 files. Clean keeps it;
// Discard saves the changes as a patch under the node's home, leaving out the ignored output and, by Codex's
// limits, the large file and the large directory, and removes the worktree. The patch brings the changes back.
func TestDiscardSavesTheChangesAndRemovesADirtyWorktree(t *testing.T) {
	t.Parallel()
	if !diskguard.ScopeAvailable() {
		t.Skip("filesystem confinement is unavailable")
	}
	m, repo, path, _ := declaring(t, "scripts: {}\n")
	require.NoError(t, m.Ensure(t.Context(), repo, "main", "tsk_1", path))
	common := run(t, path, "rev-parse", "--path-format=absolute", "--git-common-dir")
	head := run(t, path, "rev-parse", "HEAD")
	require.NoError(t, os.WriteFile(filepath.Join(path, ".gitignore"), []byte("/build/\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(path, "README.md"), []byte("half-done edit\n"), 0o600))
	require.NoError(t, os.Remove(filepath.Join(path, SetupFile)))
	require.NoError(t, os.MkdirAll(filepath.Join(path, "docs"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(path, "docs", "new.md"), []byte("new\n"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(path, "build"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(path, "build", "out.bin"), []byte("output"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(path, "big.bin"), make([]byte, snapshotMaxFileBytes+1), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(path, "evals"), 0o700))
	for i := range snapshotMaxDirFiles {
		require.NoError(t, os.WriteFile(filepath.Join(path, "evals", strconv.Itoa(i)), nil, 0o600))
	}
	objectsBefore := run(t, common, "count-objects")

	require.ErrorIs(t, m.Clean(t.Context(), path, true, func() bool { return true }), diskguard.ErrDirty)
	require.DirExists(t, path)

	saved, err := m.Discard(t.Context(), path, func() bool { return true })
	require.NoError(t, err)

	assert.NoDirExists(t, path)
	assert.Equal(t, filepath.Join(m.Root, SnapshotDir, "run_1", "tsk_1.patch"), saved.Path)
	assert.Equal(t, snapshotMaxDirFiles+1, saved.LeftOut)
	info, err := os.Stat(saved.Path)
	require.NoError(t, err)
	assert.Equal(t, info.Size(), saved.Bytes)
	assert.Less(t, saved.Bytes, int64(64<<10))
	assert.Equal(t, objectsBefore, run(t, common, "count-objects"), "the mirror gets no snapshot objects")
	assert.NotEmpty(t, run(t, common, "rev-parse", "--verify", "refs/heads/hyp/tsk_1"), "the Task's branch stays")
	entries, err := os.ReadDir(filepath.Dir(saved.Path))
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no scratch directory is left")

	restored := filepath.Join(realTempDir(t), "restored")
	run(t, common, "worktree", "add", "--detach", restored, head)
	run(t, restored, "apply", "--index", saved.Path)
	readme, err := os.ReadFile(filepath.Join(restored, "README.md")) //nolint:gosec // the test's own file
	require.NoError(t, err)
	assert.Equal(t, "half-done edit\n", string(readme))
	assert.NoFileExists(t, filepath.Join(restored, SetupFile))
	assert.FileExists(t, filepath.Join(restored, "docs", "new.md"))
	assert.FileExists(t, filepath.Join(restored, ".gitignore"))
	assert.NoDirExists(t, filepath.Join(restored, "build"))
	assert.NoFileExists(t, filepath.Join(restored, "big.bin"))
	assert.NoDirExists(t, filepath.Join(restored, "evals"))
}

// Scenario: issue #2709. An untracked empty nested Git repository makes `git ls-files --others` list `<dir>/` and
// `git add --pathspec-from-file=-` fail with exit 128 unless skipped. Discard skips it, saves the other changes, and
// removes the worktree.
func TestDiscardSkipsUntrackedEmptyNestedGitRepo(t *testing.T) {
	t.Parallel()
	if !diskguard.ScopeAvailable() {
		t.Skip("filesystem confinement is unavailable")
	}
	m, repo, path, _ := declaring(t, "scripts: {}\n")
	require.NoError(t, m.Ensure(t.Context(), repo, "main", "tsk_nested", path))
	common := run(t, path, "rev-parse", "--path-format=absolute", "--git-common-dir")
	head := run(t, path, "rev-parse", "HEAD")

	require.NoError(t, os.WriteFile(filepath.Join(path, "README.md"), []byte("kept edit\n"), 0o600))
	nested := filepath.Join(path, "nested")
	require.NoError(t, os.MkdirAll(nested, 0o700))
	run(t, nested, "init", "-q")

	saved, err := m.Discard(t.Context(), path, func() bool { return true })
	require.NoError(t, err)
	assert.NoDirExists(t, path)

	restored := filepath.Join(realTempDir(t), "restored")
	run(t, common, "worktree", "add", "--detach", restored, head)
	run(t, restored, "apply", "--index", saved.Path)
	readme, err := os.ReadFile(filepath.Join(restored, "README.md")) //nolint:gosec // the test's own file
	require.NoError(t, err)
	assert.Equal(t, "kept edit\n", string(readme))
}

// Scenario: issue #2709. A host ~/.gitconfig with diff.noprefix=true or diff.mnemonicPrefix=true must not break the
// saved patch: Discard forces standard a/ and b/ prefixes so `git apply` works as documented.
func TestDiscardForcesStandardDiffPrefixes(t *testing.T) {
	if !diskguard.ScopeAvailable() {
		t.Skip("filesystem confinement is unavailable")
	}
	cfg := filepath.Join(t.TempDir(), "gitconfig")
	require.NoError(t, os.WriteFile(cfg, []byte("[diff]\n\tnoprefix = true\n\tmnemonicPrefix = true\n"), 0o600))
	t.Setenv("GIT_CONFIG_GLOBAL", cfg)

	m, repo, path, _ := declaring(t, "scripts: {}\n")
	require.NoError(t, m.Ensure(t.Context(), repo, "main", "tsk_prefix", path))
	common := run(t, path, "rev-parse", "--path-format=absolute", "--git-common-dir")
	head := run(t, path, "rev-parse", "HEAD")

	require.NoError(t, os.WriteFile(filepath.Join(path, "README.md"), []byte("prefix edit\n"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(path, "docs"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(path, "docs", "new.md"), []byte("new\n"), 0o600))

	saved, err := m.Discard(t.Context(), path, func() bool { return true })
	require.NoError(t, err)

	raw, err := os.ReadFile(saved.Path) //nolint:gosec // the test's own file
	require.NoError(t, err)
	assert.Contains(t, string(raw), "--- a/README.md\n+++ b/README.md\n")

	restored := filepath.Join(realTempDir(t), "restored")
	run(t, common, "worktree", "add", "--detach", restored, head)
	run(t, restored, "apply", "--index", saved.Path)
	readme, err := os.ReadFile(filepath.Join(restored, "README.md")) //nolint:gosec // the test's own file
	require.NoError(t, err)
	assert.Equal(t, "prefix edit\n", string(readme))
	assert.FileExists(t, filepath.Join(restored, "docs", "new.md"))
}

// Scenario: issue #2709. Untracked files in the repository root (".") do not count against the 200-file per-directory
// cap (Codex ghost_commits.rs:633).
func TestDiscardDoesNotCountRootFilesAgainstDirCap(t *testing.T) {
	t.Parallel()
	if !diskguard.ScopeAvailable() {
		t.Skip("filesystem confinement is unavailable")
	}
	m, repo, path, _ := declaring(t, "scripts: {}\n")
	require.NoError(t, m.Ensure(t.Context(), repo, "main", "tsk_rootcap", path))
	common := run(t, path, "rev-parse", "--path-format=absolute", "--git-common-dir")
	head := run(t, path, "rev-parse", "HEAD")

	for i := range snapshotMaxDirFiles {
		require.NoError(t, os.WriteFile(filepath.Join(path, "root-"+strconv.Itoa(i)+".txt"), []byte("x\n"), 0o600))
	}

	saved, err := m.Discard(t.Context(), path, func() bool { return true })
	require.NoError(t, err)
	assert.Zero(t, saved.LeftOut)

	restored := filepath.Join(realTempDir(t), "restored")
	run(t, common, "worktree", "add", "--detach", restored, head)
	run(t, restored, "apply", "--index", saved.Path)
	assert.FileExists(t, filepath.Join(restored, "root-0.txt"))
	assert.FileExists(t, filepath.Join(restored, "root-"+strconv.Itoa(snapshotMaxDirFiles-1)+".txt"))
}
