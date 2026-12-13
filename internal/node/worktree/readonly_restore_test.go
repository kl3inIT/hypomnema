package worktree

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestVerifyAndRestoreReadOnlyDetectsHiddenIndexFlags(t *testing.T) {
	t.Parallel()

	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}

	for _, flag := range []string{"assume-unchanged", "skip-worktree"} {
		t.Run(flag, func(t *testing.T) {
			t.Parallel()

			m, repo, path, _ := declaring(t, "scripts: {}\n")
			require.NoError(t, m.Ensure(t.Context(), repo, "main", "tsk_1", path))

			want, err := m.SnapshotHead(t.Context(), path)
			require.NoError(t, err)

			tracked := filepath.Join(path, "README.md")
			before, err := os.ReadFile(tracked) //nolint:gosec // test worktree file
			require.NoError(t, err)

			run(t, path, "update-index", "--"+flag, "README.md")
			require.NoError(t, os.WriteFile(tracked, []byte("hidden tracked edit\n"), 0o600))

			res, err := m.VerifyAndRestoreReadOnly(t.Context(), path, want)
			require.NoError(t, err)
			assert.True(t, res.Restored, "hidden tracked edit under --%s must trigger restore", flag)
			assert.GreaterOrEqual(t, res.DirtyEntries, 1)

			after, err := os.ReadFile(tracked) //nolint:gosec // test worktree file
			require.NoError(t, err)
			assert.Equal(t, strings.ReplaceAll(string(before), "\r\n", "\n"), strings.ReplaceAll(string(after), "\r\n", "\n"))
			require.NoError(t, cleanStatus(t.Context(), gitPath, path), "restored worktree must satisfy cleanup status")
		})
	}
}

func TestVerifyAndRestoreReadOnlyRemovesPROnlyIgnoredTrackedFiles(t *testing.T) {
	t.Parallel()

	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}

	for _, tc := range []struct {
		name           string
		hideReadmeEdit bool
	}{
		{name: "checkout PR branch with ignored tracked files"},
		{name: "checkout PR branch with ignored tracked files and skip-worktree edit", hideReadmeEdit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			m, repo, path, _ := declaring(t, "scripts: {}\n")
			require.NoError(t, m.Ensure(t.Context(), repo, "main", "tsk_1", path))

			require.NoError(t, os.WriteFile(filepath.Join(path, ".gitignore"), []byte("generated.json\ndist/\n"), 0o600))
			run(t, path, "add", ".gitignore")
			run(t, path, "commit", "-q", "-m", "ignore generated artifacts")
			baseSHA := strings.TrimSpace(run(t, path, "rev-parse", "HEAD"))

			readmePath := filepath.Join(path, "README.md")
			readmeBefore, err := os.ReadFile(readmePath) //nolint:gosec // test worktree file
			require.NoError(t, err)

			// Create a PR branch that force-tracks files ignored on the base branch.
			run(t, path, "checkout", "-q", "-b", "pr-head")
			require.NoError(t, os.WriteFile(filepath.Join(path, "generated.json"), []byte("pr-only\n"), 0o600))
			require.NoError(t, os.MkdirAll(filepath.Join(path, "dist"), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(path, "dist", "artifact.txt"), []byte("pr-dist\n"), 0o600))
			run(t, path, "add", "-f", "generated.json", "dist/artifact.txt")
			run(t, path, "commit", "-q", "-m", "pr adds ignored tracked files")
			run(t, path, "checkout", "-q", Branch("tsk_1"))

			want, err := m.SnapshotHead(t.Context(), path)
			require.NoError(t, err)
			require.NoFileExists(t, filepath.Join(path, "generated.json"))
			require.NoFileExists(t, filepath.Join(path, "dist", "artifact.txt"))

			// Reviewer checks out the PR branch in place.
			run(t, path, "checkout", "-q", "pr-head")
			require.FileExists(t, filepath.Join(path, "generated.json"))
			require.FileExists(t, filepath.Join(path, "dist", "artifact.txt"))

			if tc.hideReadmeEdit {
				run(t, path, "update-index", "--skip-worktree", "README.md")
				require.NoError(t, os.WriteFile(readmePath, []byte("hidden edit\n"), 0o600))
			}

			res, err := m.VerifyAndRestoreReadOnly(t.Context(), path, want)
			require.NoError(t, err)
			assert.True(t, res.Restored)
			assert.Equal(t, Branch("tsk_1"), strings.TrimSpace(run(t, path, "symbolic-ref", "--short", "HEAD")))
			assert.Equal(t, baseSHA, strings.TrimSpace(run(t, path, "rev-parse", "HEAD")))
			assert.NoFileExists(t, filepath.Join(path, "generated.json"), "PR-only ignored tracked file must be removed")
			assert.NoFileExists(
				t,
				filepath.Join(path, "dist", "artifact.txt"),
				"PR-only ignored tracked directory file must be removed",
			)
			assert.Empty(t, run(t, path, "status", "--porcelain=v1", "--ignored"))
			require.NoError(t, cleanStatus(t.Context(), gitPath, path))

			readmeAfter, err := os.ReadFile(readmePath) //nolint:gosec // test worktree file
			require.NoError(t, err)
			assert.Equal(
				t,
				strings.ReplaceAll(string(readmeBefore), "\r\n", "\n"),
				strings.ReplaceAll(string(readmeAfter), "\r\n", "\n"),
			)
		})
	}
}
