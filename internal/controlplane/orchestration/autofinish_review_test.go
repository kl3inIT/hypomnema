package orchestration

import (
	"context"
	"errors"
	"path"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// Scenarios (issue #2685): a Run the GitHub App made to review a pull request no worker made finishes once its
// review ended and the pull request merged or closed, whether the App's delivery says so or the minute's pass reads
// it, and its worktree can then be removed; it stays open while the pull request is open or its review runs.

var reviewedRequest = githost.Request{Repo: githost.Repo{Host: "github.com", Path: "kl3inIT/hypomnema"}, Number: 42}

// outsideReviewRun starts the App's review of pull request 42 at statusHead and returns its Run and reviewer Task.
func outsideReviewRun(t *testing.T, w *world) (string, string) {
	t.Helper()

	w.s.newID = platform.NewID // the node's cleanup takes only well-formed Run and Task IDs

	_, err := w.s.AddRepo(t.Context(), "hypomnema", "kl3inIT/hypomnema", "", "", "", "", new(true), nil, nil)
	require.NoError(t, err)

	return outsideReviewAt(t, w, statusHead)
}

// outsideReviewAt delivers that pull request 42's head is head and returns the Run and reviewer Task of its review.
func outsideReviewAt(t *testing.T, w *world, head string) (string, string) {
	t.Helper()

	return outsideReviewOf(t, w, reviewedRequest, head)
}

// outsideReviewOf delivers that pull request req's head is head and returns the Run and reviewer Task of its review.
func outsideReviewOf(t *testing.T, w *world, req githost.Request, head string) (string, string) {
	t.Helper()

	ctx := t.Context()

	require.NoError(t, w.s.ObserveGitHubReviewHead(ctx, req, ReviewHead{
		Branch: "docs/faster", SHA: head,
		Current: func(context.Context) (string, error) { return head, nil },
	}))

	var run, task string
	require.NoError(t, w.db.QueryRowContext(ctx,
		`SELECT t.run_id, t.id FROM tasks t JOIN runs r ON r.id = t.run_id WHERE r.created_by = 'github'
		AND instr(t.spec, ?) > 0`, "Head: "+head).Scan(&run, &task))

	return run, task
}

// incorrectReview is a reviewer's summary that asks for a change: the review stall that held these Runs.
var incorrectReview = incorrectAt(statusHead)

func incorrectAt(head string) string {
	return "Verdict: incorrect\nHead: " + head + "\nEvidence: test-verified\n\n## Findings\n" +
		"- P1 `internal/x/retry.go:42`: the retry never stops.\n"
}

// worktreeRemovable says whether the control plane lets the node remove the worktree of the Run's Task.
func (w *world) worktreeRemovable(t *testing.T, run, task string) bool {
	t.Helper()

	res, err := w.s.CheckWorktreeCleanupWithProtection(t.Context(), w.node.ID, []nodeproto.WorktreePath{{
		RunID: run, TaskID: task, Path: path.Join("/srv/wt", run, task),
	}})
	require.NoError(t, err)

	return len(res.Approved) == 1
}

// reviewIn runs the reviewer Task in its own worktree, as the scheduler places it, until it succeeds with summary.
func (w *world) reviewIn(run, task, summary string) {
	w.t.Helper()

	spec := w.spec()
	spec.Worktree = path.Join("/srv/wt", run, task)
	d, err := w.create(task, spec)
	require.NoError(w.t, err)

	c := w.accept(d)
	require.NoError(w.t, w.s.ReportStarted(w.t.Context(), w.again(c), "pid:42@1", "sess_1"))
	require.NoError(w.t, w.finish(c, success(summary)))
}

func readAs(state *githost.RequestState) ReadPullRequest {
	return func(_ context.Context, f FollowedRequest) (githost.Request, githost.RequestState, error) {
		if f.Hint == nil || f.Hint.Number != reviewedRequest.Number {
			return githost.Request{}, githost.RequestState{}, githost.ErrNoRequest
		}

		return reviewedRequest, *state, nil
	}
}

// Whatever its verdict, a review Run stays open while its pull request is open (issue #2690).
var reviewSummaries = map[string]string{
	"incorrect": incorrectReview,
	"correct":   "Verdict: correct\nHead: " + statusHead + "\nEvidence: test-verified\n\nFindings: none\n",
	"unknown":   "Looked at it; no verdict.\n",
}

func TestAReviewRunOfTheAppFinishesWhenItsPullRequestMergesOrCloses(t *testing.T) {
	t.Parallel()

	for verdict, summary := range reviewSummaries {
		for _, status := range []githost.RequestStatus{githost.RequestMerged, githost.RequestClosed} {
			for _, via := range []string{"delivery", "pass"} {
				t.Run(verdict+" "+string(status)+" by "+via, func(t *testing.T) {
					t.Parallel()
					aReviewRunFinishesWhenItsPullRequestEnds(t, summary, status, via)
				})
			}
		}
	}
}

func aReviewRunFinishesWhenItsPullRequestEnds(t *testing.T, summary string, status githost.RequestStatus, via string) {
	t.Helper()

	w := newWorld(t)
	run, task := outsideReviewRun(t, w)
	w.reviewIn(run, task, summary)

	state := &githost.RequestState{Status: githost.RequestOpen, Head: statusHead}
	require.NoError(t, w.s.FollowPullRequests(t.Context(), readAs(state), true))
	w.advance(10 * autoFinishAfter)
	assert.Empty(t, w.sweep(t), "its pull request is open")
	assert.False(t, w.worktreeRemovable(t, run, task), "an open Run keeps its worktree")

	*state = githost.RequestState{Status: status, Head: statusHead, Base: "main", MergeCommit: mergeCommit(status)}
	if via == "delivery" {
		_, err := w.s.SettleClosedPullRequest(t.Context(), reviewedRequest, *state)
		require.NoError(t, err)
	} else {
		require.NoError(t, w.s.FollowPullRequests(t.Context(), readAs(state), true))
	}

	w.advance(autoFinishAfter)
	assert.Equal(t, []string{run}, w.sweepReading(t, readAs(state)), "a close is read again first")
	assert.Equal(t, RunFinished, w.runStatus(t, run))
	assert.True(t, w.worktreeRemovable(t, run, task), "a finished Run's worktree can be removed")
}

func mergeCommit(status githost.RequestStatus) string {
	if status == githost.RequestMerged {
		return "9f8e7d6c5b4a39281706f5e4d3c2b1a098765432"
	}

	return ""
}

func TestAReviewRunOfTheAppWhoseReviewRunsStaysOpenWhenItsPullRequestMerges(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	run, task := outsideReviewRun(t, w)
	w.start(task)

	_, err := w.s.SettleClosedPullRequest(t.Context(), reviewedRequest,
		githost.RequestState{Status: githost.RequestMerged, Head: statusHead})
	require.NoError(t, err)

	w.advance(10 * autoFinishAfter)
	assert.Empty(t, w.sweep(t), "its review is still at work")
	assert.Equal(t, RunOpen, w.runStatus(t, run))
}

// Each push of a pull request no worker made gets a Run of its own; the third incorrect verdict waits for the owner.
// None of those Runs is held once the pull request merged.
func TestReviewRunsOfTheAppWaitingForTheOwnerFinishWhenTheirPullRequestMerges(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	run, task := outsideReviewRun(t, w)
	w.reviewIn(run, task, incorrectReview)
	runs := []string{run}

	for _, head := range []string{statusNewHead, "e56c066b1b2c3d4e5f60718293a4b5c6d7e8f9a0"} {
		run, task := outsideReviewAt(t, w, head)
		w.reviewIn(run, task, incorrectAt(head))
		runs = append(runs, run)
	}

	stall, err := activeReviewStall(t.Context(), w.s.read(), runs[2])
	require.NoError(t, err)
	require.NotNil(t, stall)
	require.True(t, stall.WaitingForOwner, "the third round asks the owner")

	w.advance(10 * autoFinishAfter)
	assert.Empty(t, w.sweep(t), "every Run is held while the pull request is open")

	_, err = w.s.SettleClosedPullRequest(t.Context(), reviewedRequest,
		githost.RequestState{Status: githost.RequestMerged, Head: statusHead})
	require.NoError(t, err)

	w.advance(autoFinishAfter)
	assert.ElementsMatch(t, runs, w.sweep(t))
}

func TestAReviewRunOfTheAppWhosePullRequestReopenedStaysOpen(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	run, task := outsideReviewRun(t, w)
	w.reviewIn(run, task, incorrectReview)

	_, err := w.s.SettleClosedPullRequest(t.Context(), reviewedRequest,
		githost.RequestState{Status: githost.RequestClosed, Head: statusHead})
	require.NoError(t, err)
	reopened, err := w.s.ReopenPullRequest(t.Context(), reviewedRequest)
	require.NoError(t, err)
	assert.Equal(t, 1, reopened)

	w.advance(10 * autoFinishAfter)
	assert.Empty(t, w.sweep(t), "the pull request is open again")
	assert.Equal(t, RunOpen, w.runStatus(t, run))
}

// The pull request was closed, then reopened while the control plane was down, so no delivery said so: the Run's
// last word is closed. The sweep reads the host before it finishes the Run and keeps it open.
func TestAReviewRunOfTheAppWhosePullRequestReopenedUnseenStaysOpen(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"read open", "read fails"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			run, task := outsideReviewRun(t, w)
			w.reviewIn(run, task, incorrectReview)

			_, err := w.s.SettleClosedPullRequest(t.Context(), reviewedRequest,
				githost.RequestState{Status: githost.RequestClosed, Head: statusHead})
			require.NoError(t, err)

			read := readAs(&githost.RequestState{Status: githost.RequestOpen, Head: statusHead})
			if name == "read fails" {
				read = func(context.Context, FollowedRequest) (githost.Request, githost.RequestState, error) {
					return githost.Request{}, githost.RequestState{}, errors.New("host unreachable")
				}
			}

			w.advance(10 * autoFinishAfter)
			done, _ := w.s.FinishSettledRuns(t.Context(), read)
			assert.Empty(t, done, "its pull request may be open again")
			assert.Equal(t, RunOpen, w.runStatus(t, run))
			assert.False(t, w.worktreeRemovable(t, run, task), "an open Run keeps its worktree")
		})
	}
}

// A pass reads the pull request closed, and a delivery says it reopened before the pass writes what it read: the
// pass's read is stale and writes nothing.
func TestAStaleReadOfAReviewedPullRequestWritesNothing(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	run, task := outsideReviewRun(t, w)
	w.reviewIn(run, task, incorrectReview)

	_, err := w.s.SettleClosedPullRequest(t.Context(), reviewedRequest,
		githost.RequestState{Status: githost.RequestClosed, Head: statusHead})
	require.NoError(t, err)

	read := func(ctx context.Context, f FollowedRequest) (githost.Request, githost.RequestState, error) {
		if f.Hint == nil || f.Hint.Number != reviewedRequest.Number {
			return githost.Request{}, githost.RequestState{}, githost.ErrNoRequest
		}

		_, err := w.s.ReopenPullRequest(ctx, reviewedRequest)
		require.NoError(t, err)

		return reviewedRequest, githost.RequestState{Status: githost.RequestClosed, Head: statusHead}, nil
	}
	require.NoError(t, w.s.FollowPullRequests(t.Context(), read, true))

	state, err := w.s.read().PullRequestLatestState(t.Context(), store.PullRequestLatestStateParams{
		RunID: nullString(run), Url: requestURL(githost.GitHub, reviewedRequest),
	})
	require.NoError(t, err)
	assert.Equal(t, string(PullRequestReopened), state, "the delivery came after the read")
}

// Two Runs are held on closed pull requests, and 43 reopened while the control plane was down. When the sweep starts,
// 42's Run is quiet and 43's is a second short, so only 42 is read; that read takes two seconds, after which 43's Run
// is quiet too. Its close was never read again, so it stays open.
func TestAReviewRunQuietOnlyAfterTheReadsStaysOpenUntilItsCloseIsReadAgain(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	first, _ := outsideReviewRun(t, w)
	w.reviewIn(first, w.reviewerOf(t, first), incorrectReview)

	other := reviewedRequest
	other.Number = 43
	otherHead := "f00dfeedb1b2c3d4e5f60718293a4b5c6d7e8f9a"
	second, task := outsideReviewOf(t, w, other, otherHead)
	w.reviewIn(second, task, incorrectAt(otherHead))

	closed := githost.RequestState{Status: githost.RequestClosed, Head: statusHead}
	_, err := w.s.SettleClosedPullRequest(t.Context(), reviewedRequest, closed)
	require.NoError(t, err)
	w.advance(10 * time.Second)
	_, err = w.s.SettleClosedPullRequest(t.Context(), other,
		githost.RequestState{Status: githost.RequestClosed, Head: otherHead})
	require.NoError(t, err)
	w.advance(autoFinishAfter - time.Second)

	var read []int
	slowRead := func(_ context.Context, f FollowedRequest) (githost.Request, githost.RequestState, error) {
		read = append(read, f.Hint.Number)
		w.advance(2 * time.Second)

		if f.Hint.Number == other.Number {
			return other, githost.RequestState{Status: githost.RequestOpen, Head: otherHead}, nil
		}

		return reviewedRequest, closed, nil
	}

	assert.Equal(t, []string{first}, w.sweepReading(t, slowRead))
	assert.Equal(t, []int{42}, read, "only the Run quiet at the start is read")
	assert.Equal(t, RunOpen, w.runStatus(t, second), "its close was not read again")
	assert.False(t, w.worktreeRemovable(t, second, task), "an open Run keeps its worktree")

	assert.Empty(t, w.sweepReading(t, slowRead), "the next pass reads 43 open again")
	assert.Equal(t, RunOpen, w.runStatus(t, second))
}

// reviewerOf is the reviewer Task of the App's review Run.
func (w *world) reviewerOf(t *testing.T, run string) string {
	t.Helper()

	var task string
	require.NoError(t, w.db.QueryRowContext(t.Context(), `SELECT id FROM tasks WHERE run_id = ?`, run).Scan(&task))

	return task
}
