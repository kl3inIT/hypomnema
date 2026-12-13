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
