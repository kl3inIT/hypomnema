package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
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

// Scenario (issue #2955, row 5): a Dispatch of a Task whose worktree is already on the node. A new session of a Task that
// writes is told what the host has, whatever ended the earlier Dispatch, also when the fetch fails; a resumed session or
// a read-only Task makes the node fetch nothing and say nothing of it.
func TestThePromptSaysWhatTheHostHasThatAnExistingWorktreeLacks(t *testing.T) {
	t.Parallel()

	const (
		uncommitted = " This directory may hold changes that are not committed: check `git status` before you edit, and " +
			"discard none you did not make."
		ahead = " `hyp/tsk_1` on the host has 2 commits this worktree lacks: merge them with " +
			"`git fetch origin hyp/tsk_1 && git merge FETCH_HEAD`."
		unread = " The node could not read `hyp/tsk_1` from the host, which may have commits this worktree lacks."
	)

	for _, tc := range []struct {
		name     string
		offer    func(o *nodeproto.Offer)
		accepted nodeproto.Accepted
		gone     bool
		want     string
		fetches  bool
	}{
		{name: "recovery", accepted: nodeproto.Accepted{Recovery: true}, want: uncommitted + ahead, fetches: true},
		{name: "new session without a recovery", want: uncommitted + ahead, fetches: true},
		{name: "GitLab", want: uncommitted + ahead, fetches: true, offer: func(o *nodeproto.Offer) {
			o.RepoHost, o.RepoKind = "gitlab.company.example", "gitlab"
		}},
		{name: "host unreachable", gone: true, accepted: nodeproto.Accepted{Recovery: true}, want: uncommitted + unread},
		{name: "session the acceptance names", accepted: nodeproto.Accepted{CLISessionRef: "ses_1"}},
		{name: "session the offer names", offer: func(o *nodeproto.Offer) { o.CLISessionRef = "ses_1" }},
		{name: "read-only role", offer: func(o *nodeproto.Offer) { o.RoleRouted, o.Profile = true, "explorer" }},
		{name: "reviewer", offer: func(o *nodeproto.Offer) { o.Profile = "reviewer" }},
		{name: "read-only Task", offer: func(o *nodeproto.Offer) { o.ReadOnly = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			origin := t.TempDir()
			repo := filepath.Join(origin, "acme", "widgets")
			require.NoError(t, os.MkdirAll(repo, 0o700))
			gitRun(t, repo, "init", "-q", "-b", "main")
			gitRun(t, repo, "commit", "-q", "--allow-empty", "-m", "base")

			g := newRig(t, "success")
			g.sup.Worktrees = worktree.Maker{Root: t.TempDir(), URL: filepath.ToSlash(origin) + "/%s"}
			d := g.dispatch()
			d.Offer.Repo, d.Offer.RepoHost, d.Offer.RepoKind, d.Offer.Base = "acme/widgets", "github.com", "github", "main"
			if tc.offer != nil {
				tc.offer(&d.Offer)
			}
			d.Accepted = &tc.accepted
			src, err := g.sup.repoSource(d.Offer)
			require.NoError(t, err)
			wt := d.Offer.Worktree
			_, err = g.sup.Worktrees.EnsureWriter(t.Context(), src, "main", "hyp/tsk_1", "tsk_1", wt)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(wt, "half.txt"), []byte("half\n"), 0o600))
			head := gitRun(t, wt, "rev-parse", "HEAD")

			gitRun(t, repo, "switch", "-q", "-c", "hyp/tsk_1")
			gitRun(t, repo, "commit", "-q", "--allow-empty", "-m", "one")
			gitRun(t, repo, "commit", "-q", "--allow-empty", "-m", "two")
			if tc.gone {
				require.NoError(t, os.Rename(repo, repo+".gone"))
			}

			rt := &reviewPromptCapture{}
			require.ErrorIs(t, g.sup.Start(t.Context(), rt, d, newReporter()), errReviewPromptCaptured)

			if preservesReadOnlyWorktree(d.Offer) {
				assert.Contains(t, rt.prompt, "on branch hyp/tsk_1, started from main. ")
			} else {
				assert.Contains(t, rt.prompt, "on branch hyp/tsk_1, already here, now at commit "+head+"."+tc.want+" Commit your")
			}
			if tc.want == "" {
				assert.NotContains(t, rt.prompt, uncommitted)
				assert.NotContains(t, rt.prompt, "this worktree lacks")
			}
			assert.Equal(t, head, gitRun(t, wt, "rev-parse", "HEAD"))
			assert.Equal(t, "?? half.txt", gitRun(t, wt, "status", "--porcelain"))
			assert.Equal(t, tc.fetches, gitRun(t, wt, "for-each-ref", "refs/remotes/origin/hyp/tsk_1") != "", "a fetch ran")
		})
	}
}

// promptKeeper is a runtime that keeps the prompt it was given and starts the worker as the one it wraps does.
type promptKeeper struct {
	Runtime
	prompt string
}

func (p *promptKeeper) Prepare(ctx context.Context, d statedb.Dispatch) (Launch, error) {
	p.prompt = Prompt(d)

	launch, err := p.Runtime.Prepare(ctx, d)
	launch.First = append(launch.First, []byte(shim.CloseLine)) // the fake CLI ends at the end of its input

	return launch, err
}

// Scenario (issue #2971): the launch fails after the worktree was made with kept commits beside it. The next Dispatch,
// in that existing worktree, is told of them, and the one after a worker was told is not.
func TestKeptCommitsAreToldOnceAfterAFailedLaunch(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		session string
	}{
		{name: "new session"},
		{name: "resumed session", session: "ses_1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			origin := t.TempDir()
			repo := filepath.Join(origin, "acme", "widgets")
			require.NoError(t, os.MkdirAll(repo, 0o700))
			gitRun(t, repo, "init", "-q", "-b", "main")
			gitRun(t, repo, "commit", "-q", "--allow-empty", "-m", "base")

			g := newRig(t, "success")
			g.sup.Worktrees = worktree.Maker{Root: t.TempDir(), URL: filepath.ToSlash(origin) + "/%s"}
			dispatch := func(id string) statedb.Dispatch {
				d := g.dispatch()
				d.ID = id
				d.Offer.Repo, d.Offer.RepoHost, d.Offer.RepoKind = "acme/widgets", "github.com", "github"
				d.Offer.Base, d.Offer.CLISessionRef = "main", tc.session

				return d
			}
			src, err := g.sup.repoSource(dispatch("dsp_0").Offer)
			require.NoError(t, err)
			seed := filepath.Join(t.TempDir(), "seed")
			require.NoError(t, g.sup.Worktrees.Ensure(t.Context(), src, "main", "seed", seed))
			local := gitRun(t, seed, "commit-tree", "-p", "HEAD", "-m", "only on this node", "HEAD^{tree}")
			gitRun(t, seed, "update-ref", "refs/heads/hyp/tsk_1", local)
			kept := "kept at `refs/hypomnema/kept/tsk_1/" + local + "`"

			failed := &reviewPromptCapture{}
			require.ErrorIs(t, g.sup.Start(t.Context(), failed, dispatch("dsp_0"), newReporter()), errReviewPromptCaptured)
			require.Contains(t, failed.prompt, kept)

			told := &promptKeeper{Runtime: g.rt}
			r := newReporter()
			require.NoError(t, g.sup.Start(t.Context(), told, dispatch("dsp_1"), r))
			assert.Contains(t, told.prompt, "already here, now at commit ")
			assert.Contains(t, told.prompt, "This node's copy of the repository had a local `hyp/tsk_1` at `"+local+
				"`, with 1 commit this worktree lacks, copied from the host earlier or made on this node. It is "+kept)
			r.wait(t)

			third := &reviewPromptCapture{}
			require.ErrorIs(t, g.sup.Start(t.Context(), third, dispatch("dsp_2"), newReporter()), errReviewPromptCaptured)
			assert.Contains(t, third.prompt, "already here, now at commit ")
			assert.NotContains(t, third.prompt, "This node's copy of the repository")
		})
	}
}
