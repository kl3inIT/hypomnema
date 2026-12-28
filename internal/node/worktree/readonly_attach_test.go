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

// A copy of the worktree shares its HEAD and index, so a checkout there of a commit that no longer tracks an ignored
// file leaves the worktree's own copy of it, with whatever setup wrote there, for attaching HEAD to overwrite.
func TestAttachHeadKeepsAnIgnoredFileTheBranchTracks(t *testing.T) {
	t.Parallel()

	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}

	m, repo, path, _ := declaring(t, "scripts: {}\n")
	require.NoError(t, m.Ensure(t.Context(), repo, "main", "tsk_1", path))

	generated := filepath.Join(path, "generated.json")
	require.NoError(t, os.WriteFile(filepath.Join(path, ".gitignore"), []byte("generated.json\n"), 0o600))
	require.NoError(t, os.WriteFile(generated, []byte("tracked\n"), 0o600))
	run(t, path, "add", ".gitignore")
	run(t, path, "add", "--force", "generated.json")
	run(t, path, "commit", "-q", "-m", "track an ignored file")
	tree := strings.TrimSpace(run(t, path, "rev-parse", "HEAD^{tree}"))

	run(t, path, "rm", "-q", "--cached", "generated.json")
	run(t, path, "commit", "-q", "-m", "stop tracking it")
	untracked := strings.TrimSpace(run(t, path, "rev-parse", "HEAD"))
	run(t, path, "reset", "-q", "--soft", "HEAD^")

	run(t, path, "update-ref", "--no-deref", "HEAD", untracked)
	run(t, path, "read-tree", untracked)
	require.NoError(t, os.WriteFile(generated, []byte("setup-output\n"), 0o600))

	attached, err := m.AttachHead(t.Context(), path, Branch("tsk_1"))
	require.NoError(t, err)
	assert.True(t, attached)

	content, err := os.ReadFile(generated) //nolint:gosec // test worktree file
	require.NoError(t, err)
	assert.Equal(t, "setup-output\n", string(content))
	assert.Equal(t, Branch("tsk_1"), strings.TrimSpace(run(t, path, "symbolic-ref", "--short", "HEAD")))
	assert.Equal(t, tree, strings.TrimSpace(run(t, path, "write-tree")), "the index is the branch's")
}
