package acp

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/runner"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/node/worktree"
)

type failingPrepare struct{ *ACPRuntime }

var errPrepare = errors.New("prepare failed")

func (failingPrepare) Prepare(context.Context, statedb.Dispatch) (runner.Launch, error) {
	return runner.Launch{}, errPrepare
}

// Scenario: the node's kept commits are still to be told when an ACP agent answers initialize and then refuses to
// open its session, so no prompt was sent. The next Dispatch's session/prompt names them, and the one after does not
// (issue #2971).
func TestKeptCommitsAreToldWithTheACPPrompt(t *testing.T) {
	t.Parallel()

	origin := t.TempDir()
	repo := filepath.Join(origin, "acme", "widgets")
	require.NoError(t, os.MkdirAll(repo, 0o700))
	testGit(t, repo, "init", "-q", "-b", "main")
	testGit(t, repo, "commit", "-q", "--allow-empty", "-m", "base")

	g := newRig(t, "success")
	g.sup.Worktrees = worktree.Maker{Root: t.TempDir(), URL: filepath.ToSlash(origin) + "/%s"}

	src, err := worktree.SourceOf("github.com", "github", "acme/widgets", "")
	require.NoError(t, err)

	seed := filepath.Join(t.TempDir(), "seed")
	require.NoError(t, g.sup.Worktrees.Ensure(t.Context(), src, "main", "seed", seed))
	local := testGit(t, seed, "commit-tree", "-p", "HEAD", "-m", "only on this node", "HEAD^{tree}")
	testGit(t, seed, "update-ref", "refs/heads/hyp/tsk_1", local)
	kept := "This node's copy of the repository had a local `hyp/tsk_1` at `" + local +
		"`, with 1 commit this worktree lacks, copied from the host earlier or made on this node. It is kept at " +
		"`refs/hypomnema/kept/tsk_1/" + local + "`: read it"

	start := func(rt runner.Runtime, id, mode string) (*reporter, error) {
		g.rt.Env = []string{"FAKE_ACP=" + mode}
		d := g.dispatch("opencode", "")
		d.ID = id
		d.Offer.DispatchID = id
		d.Offer.Repo, d.Offer.RepoHost, d.Offer.RepoKind, d.Offer.Base = "acme/widgets", "github.com", "github", "main"
		r := newReporter()

		return r, g.sup.Start(t.Context(), rt, d, r)
	}

	_, err = start(failingPrepare{g.rt}, "dsp_0", "success")
	require.ErrorIs(t, err, errPrepare)

	refused, err := start(g.rt, "dsp_1", "startup-401-file")
	require.NoError(t, err)
	refused.wait(t)
	require.Equal(t, "initialize\nsession/new", g.file("methods.txt"), "no prompt was sent")

	told, err := start(g.rt, "dsp_2", "success")
	require.NoError(t, err)
	told.wait(t)
	assert.Equal(t, "initialize\nsession/new\nsession/prompt", g.file("methods.txt"))
	assert.Contains(t, g.file("prompt.txt"), kept)

	after, err := start(g.rt, "dsp_3", "success")
	require.NoError(t, err)
	after.wait(t)
	assert.Contains(t, g.file("prompt.txt"), "already here, now at commit ")
	assert.NotContains(t, g.file("prompt.txt"), "This node's copy of the repository")
}

func testGit(t *testing.T, dir string, args ...string) string {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), "git", //nolint:gosec // the test's own git commands
		append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))

	return strings.TrimSpace(string(out))
}
