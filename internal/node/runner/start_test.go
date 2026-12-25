package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/worktree"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Scenario (issue #2955): the node makes the worktree, then the prompt says where it really started. A read-only Task
// starts from the start branch and is told so, whatever the host has on the Task's branch.
func TestThePromptSaysWhereTheWorktreeStarted(t *testing.T) {
	t.Parallel()

	onHost := func(push string) func(string) string {
		return func(pushed string) string {
			return "started from commit " + pushed + ", then the head of `" + push + "` on the host. "
		}
	}
	fromMain := func(string) string { return "started from main. " }

	for _, tc := range []struct {
		name  string
		offer func(o *nodeproto.Offer)
		// pushed is the branch the host has beside main.
		pushed   string
		recovery bool
		want     func(pushed string) string
	}{
		{name: "GitHub", pushed: "hyp/tsk_1", want: onHost("hyp/tsk_1"), offer: func(o *nodeproto.Offer) {
			o.StartFrom, o.PushBranch = "main", "hyp/tsk_1"
		}},
		{name: "GitLab", pushed: "hyp/tsk_1", want: onHost("hyp/tsk_1"), offer: func(o *nodeproto.Offer) {
			o.RepoHost, o.RepoKind = "gitlab.company.example", "gitlab"
		}},
		{name: "continued Task", pushed: "hyp/tsk_0", want: onHost("hyp/tsk_0"), offer: func(o *nodeproto.Offer) {
			o.StartFrom, o.PushBranch = "hyp/tsk_0", "hyp/tsk_0"
		}},
		{name: "older control plane, a recovery", pushed: "hyp/tsk_1", want: onHost("hyp/tsk_1"),
			recovery: true, offer: func(*nodeproto.Offer) {}},
		{name: "nothing pushed", pushed: "other", want: fromMain, offer: func(*nodeproto.Offer) {}},
		{name: "read-only role", pushed: "hyp/tsk_1", want: fromMain, offer: func(o *nodeproto.Offer) {
			o.RoleRouted, o.Profile = true, "explorer"
		}},
		{name: "reviewer", pushed: "hyp/tsk_1", want: fromMain, offer: func(o *nodeproto.Offer) {
			o.Profile = "reviewer"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			origin := t.TempDir()
			repo := filepath.Join(origin, "acme", "widgets")
			require.NoError(t, os.MkdirAll(repo, 0o700))
			gitRun(t, repo, "init", "-q", "-b", "main")
			gitRun(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
			base := gitRun(t, repo, "rev-parse", "HEAD")

			g := newRig(t, "success")
			g.sup.Worktrees = worktree.Maker{Root: t.TempDir(), URL: filepath.ToSlash(origin) + "/%s"}
			seed := g.dispatch()
			seed.Offer.Repo, seed.Offer.RepoHost, seed.Offer.RepoKind = "acme/widgets", "github.com", "github"
			seed.Offer.Base = "main"
			tc.offer(&seed.Offer)
			seed.Accepted = &nodeproto.Accepted{Recovery: tc.recovery}
			src, err := g.sup.repoSource(seed.Offer)
			require.NoError(t, err)
			require.NoError(t, g.sup.Worktrees.Ensure(t.Context(), src, "main", "seed", filepath.Join(t.TempDir(), "seed")),
				"the node has a mirror from before the push")

			gitRun(t, repo, "switch", "-q", "-c", tc.pushed)
			gitRun(t, repo, "commit", "-q", "--allow-empty", "-m", "pushed")
			pushed := gitRun(t, repo, "rev-parse", "HEAD")

			rt := &reviewPromptCapture{}
			require.ErrorIs(t, g.sup.Start(t.Context(), rt, seed, newReporter()), errReviewPromptCaptured)

			text := tc.want(pushed)
			assert.Contains(t, rt.prompt, "on branch hyp/tsk_1, "+text)
			assert.Equal(t, tc.recovery, strings.Contains(rt.prompt, recoveryNote))
			head := gitRun(t, seed.Offer.Worktree, "rev-parse", "HEAD")
			if text == fromMain("") {
				assert.Equal(t, base, head)
			} else {
				assert.Equal(t, pushed, head)
			}
		})
	}
}
