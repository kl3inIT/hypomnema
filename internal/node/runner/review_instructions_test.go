package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/node/worktree"
)

type reviewPromptCapture struct {
	prompt string
}

var errReviewPromptCaptured = errors.New("captured the review prompt")

func (r *reviewPromptCapture) Adopted([]byte) Turn { return nil }

func (r *reviewPromptCapture) Prepare(_ context.Context, d statedb.Dispatch) (Launch, error) {
	r.prompt = Prompt(d)

	return Launch{}, errReviewPromptCaptured
}

func TestReviewPromptGetsInstructionsForThePinnedDiff(t *testing.T) {
	t.Parallel()

	origin := t.TempDir()
	repo := filepath.Join(origin, "acme", "widgets")
	require.NoError(t, os.MkdirAll(repo, 0o700))
	gitRun(t, repo, "init", "-q", "-b", "main")
	gitRun(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	gitRun(t, repo, "switch", "-q", "-c", "change")

	files := map[string]string{
		"AGENTS.md":        "Root review rule (from the head).\n",
		"CLAUDE.md":        "@AGENTS.md\n",
		"web/AGENTS.md":    "Web review rule.\n",
		"web/ui/widget.ts": "export const widget = 42;\n",
	}
	for path, body := range files {
		full := filepath.Join(repo, path)
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o700))
		require.NoError(t, os.WriteFile(full, []byte(body), 0o600))
	}
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "commit", "-qm", "review this head")
	head := gitRun(t, repo, "rev-parse", "HEAD")
	gitRun(t, repo, "update-ref", "refs/pull/42/head", head)
	gitRun(t, repo, "switch", "-q", "main")
	gitRun(t, repo, "branch", "-D", "change")

	g := newRig(t, "success")
	g.sup.Worktrees = worktree.Maker{Root: t.TempDir(), URL: filepath.ToSlash(origin) + "/%s"}

	d := g.dispatch()
	d.Offer.Profile, d.Offer.RoleRouted = "reviewer", true
	d.Offer.Repo, d.Offer.RepoHost, d.Offer.RepoKind, d.Offer.Base = "acme/widgets", "github.com", "github", "main"
	d.Offer.Spec = fmt.Sprintf("Review pull request: https://github.com/acme/widgets/pull/42\nHead: %s\n", head)
	rt := &reviewPromptCapture{}

	require.ErrorIs(t, g.sup.Start(t.Context(), rt, d, newReporter()), errReviewPromptCaptured)

	assert.Equal(t, 1, strings.Count(rt.prompt, files["AGENTS.md"]))
	assert.Contains(t, rt.prompt, "web/AGENTS.md")
	assert.Contains(t, rt.prompt, files["web/AGENTS.md"])
}
