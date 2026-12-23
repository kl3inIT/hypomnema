package orchestration

import (
	"context"
	"errors"
	"io/fs"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// statusHost is a host the `review` status is read from and posted to: one pull request state for every read,
// unless byNumber names one for the request's number. find finds a branch's pull request; without it a branch has
// none.
type statusHost struct {
	state    githost.RequestState
	byNumber map[int]githost.RequestState
	readErr  error
	reads    int
	find     ReadPullRequest
	finds    []string
	posted   []ReviewStatus
}

func (h *statusHost) host() ReviewStatusHost {
	return ReviewStatusHost{
		Find: func(ctx context.Context, f FollowedRequest) (githost.Request, githost.RequestState, error) {
			h.finds = append(h.finds, f.Branch)
			if h.find == nil {
				return githost.Request{}, githost.RequestState{}, githost.ErrNoRequest
			}

			return h.find(ctx, f)
		},
		Read: func(_ context.Context, _ githost.Kind, r githost.Request) (githost.RequestState, error) {
			h.reads++
			if st, ok := h.byNumber[r.Number]; ok {
				return st, h.readErr
			}

			return h.state, h.readErr
		},
		Post: func(_ context.Context, s ReviewStatus) error {
			h.posted = append(h.posted, s)

			return nil
		},
	}
}

var reviewRequest840 = githost.Request{Repo: githost.Repo{Host: "github.com", Path: "owner/repo"}, Number: 840}

const (
	statusHead    = "0c6ca51b4e1f2a3b4c5d6e7f8a9b0c1d2e3f4a5b"
	statusNewHead = "d45b955b0a1b2c3d4e5f60718293a4b5c6d7e8f9"
)

// Scenario (issue #1279): a reviewer's verdict correct for a head posts the commit status `review` = success on
// exactly that head, naming the reviewer Task, once. A push makes a new head, which has none until it is reviewed; its own correct verdict posts it there.
func TestACorrectVerdictPostsReviewSuccessOnExactlyItsHead(t *testing.T) {
	t.Parallel()

	world := newWorld(t)
	ctx := t.Context()
	review := world.tasks(NewTask{Ref: "review", Profile: "reviewer", Spec: reviewSpec + "\nHead: " + statusHead})[0]
	finishReview(world, review.ID, "Verdict: correct\nHead: "+statusHead+"\nEvidence: test-verified", nil)

	h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: statusHead}}
	require.NoError(t, world.s.PostReviewStatuses(ctx, h.host()))
	require.Len(t, h.posted, 1)
	assert.Equal(t, ReviewStatus{
		PullRequest: reviewPR, Kind: githost.GitHub, Request: reviewRequest840, Head: statusHead,
		State: githost.StatusSuccess, Description: "correct: reviewed by Task " + review.ID, TaskID: review.ID,
	}, h.posted[0])

	require.NoError(t, world.s.PostReviewStatuses(ctx, h.host()))
	assert.Len(t, h.posted, 1, "a status is posted once")

	h.state.Head = statusNewHead
	require.NoError(t, world.s.PostReviewStatuses(ctx, h.host()))
	assert.Len(t, h.posted, 1, "a new head has none until it is reviewed")

	later := world.tasks(NewTask{Ref: "later", Profile: "reviewer", Spec: reviewSpec + "\nHead: " + statusNewHead})[0]
	finishReview(world, later.ID, "Verdict: correct\nHead: "+statusNewHead+"\nEvidence: test-verified", nil)
	require.NoError(t, world.s.PostReviewStatuses(ctx, h.host()))
	require.Len(t, h.posted, 2)
	assert.Equal(t, statusNewHead, h.posted[1].Head)
	assert.Equal(t, githost.StatusSuccess, h.posted[1].State)
	assert.Equal(t, later.ID, h.posted[1].TaskID)
}

// Scenario (issue #1279, review round 1): a status goes only on the very head a verdict names. A head that shares
// the verdict's first digits is another commit and gets nothing; a verdict naming an abbreviated head names no
// commit exactly, and gets nothing either.
func TestAVerdictGoesOnlyOnTheExactHeadItNames(t *testing.T) {
	t.Parallel()

	const sharing = "0c6ca51bffffffffffffffffffffffffffffffff"

	for _, scenario := range []struct{ name, verdictHead, prHead string }{
		{"a head sharing its prefix", statusHead, sharing},
		{"an abbreviated verdict", "0c6ca51b", statusHead},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()

			world := newWorld(t)
			review := world.tasks(NewTask{Ref: "review", Profile: "reviewer",
				Spec: reviewSpec + "\nHead: " + scenario.verdictHead})[0]
			finishReview(world, review.ID, "Verdict: correct\nHead: "+scenario.verdictHead, nil)

			h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: scenario.prHead}}
			require.NoError(t, world.s.PostReviewStatuses(t.Context(), h.host()))
			assert.Empty(t, h.posted)
		})
	}
}

// Scenario (issue #1279): the pull request moved past the reviewed head before the status was posted. Nothing is
// posted, on either head, and the verdict is not read again.
func TestAVerdictOnAHeadThePullRequestMovedPastPostsNothing(t *testing.T) {
	t.Parallel()

	world := newWorld(t)
	ctx := t.Context()
	review := world.tasks(NewTask{Ref: "review", Profile: "reviewer", Spec: reviewSpec + "\nHead: " + statusHead})[0]
	finishReview(world, review.ID, "Verdict: correct\nHead: "+statusHead, nil)

	h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: statusNewHead}}
	require.NoError(t, world.s.PostReviewStatuses(ctx, h.host()))
	assert.Empty(t, h.posted)

	require.NoError(t, world.s.PostReviewStatuses(ctx, h.host()))
	assert.Equal(t, 1, h.reads, "a dropped status is not read again")

	h.state = githost.RequestState{Status: githost.RequestMerged, Head: statusHead}
	other := world.tasks(NewTask{Ref: "other", Profile: "reviewer",
		Spec: "Review pull request: https://github.com/owner/repo/pull/841\nHead: " + statusHead})[0]
	finishReview(world, other.ID, "Verdict: correct\nHead: "+statusHead, nil)
	require.NoError(t, world.s.PostReviewStatuses(ctx, h.host()))
	assert.Empty(t, h.posted, "a pull request no longer open gets none")
}

// An incorrect verdict fails GitHub's review status, while a blocked review leaves it pending.
// Each posts on the head it judged and carries the review's first finding.
func TestAnIncorrectOrBlockedVerdictPostsItsFirstFinding(t *testing.T) {
	t.Parallel()

	for _, scenario := range []struct {
		name, summary, description string
		state                      githost.StatusState
	}{
		{"incorrect", "Verdict: incorrect\nHead: " + statusHead + "\nEvidence: test-verified\nMerge state: CLEAN\n\n" +
			"Hold the pull request.\n\n## Execution\n\n- `go test ./...` passed.\n\n## Findings\n\n" +
			"- **P1 — The change loses data.** A retry drops the row.\n- P2 — a typo.",
			"incorrect: P1 — The change loses data. A retry drops the row.", githost.StatusFailure},
		{"inline", "Verdict: incorrect\nHead: " + statusHead + "\nFindings: [P1] the change loses data",
			"incorrect: [P1] the change loses data", githost.StatusFailure},
		{"blocked", "Verdict: blocked\nHead: " + statusHead + "\nEvidence: blocked\n\nThe test database would not start.",
			"blocked: The test database would not start.", githost.StatusPending},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()

			world := newWorld(t)
			review := world.tasks(NewTask{Ref: "review", Profile: "reviewer",
				Spec: reviewSpec + "\nHead: " + statusHead})[0]
			finishReview(world, review.ID, scenario.summary, nil)

			h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: statusHead}}
			require.NoError(t, world.s.PostReviewStatuses(t.Context(), h.host()))
			require.Len(t, h.posted, 1)
			assert.Equal(t, scenario.state, h.posted[0].State)
			assert.Equal(t, statusHead, h.posted[0].Head)
			assert.Equal(t, scenario.description, h.posted[0].Description)
		})
	}
}

// Scenario (issue #1279, review round 1): a quick Task's pull request needs no worker review. It is kept when the
// Task succeeds, so the coordinator may finish the Run at once: the next pass finds the pull request by the Task's
// branch and posts `review` = success, saying why, on its head, and on a new head once pushed. A narrow Task's
// pull request in the same Run gets none until it is reviewed. Once merged it is not looked up again.
func TestAQuickTasksPullRequestGetsReviewSuccessWithItsReason(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	var err error

	w.run, err = w.s.CreateRun(ctx, NewRun{Objective: "Ship two changes", CreatedBy: "pi", Repo: "kl3inIT/hypomnema"})
	require.NoError(t, err)

	tasks := w.tasks(NewTask{Ref: "quick", Profile: "implementer", Kind: "quick", Spec: "rename the setting"},
		NewTask{Ref: "narrow", Profile: "implementer", Kind: "narrow", Spec: "fix the retry"})
	quick := tasks[0]

	for _, task := range tasks {
		_, c := w.start(task.ID)
		if task.ID == quick.ID {
			recordPush(t, w, c, task, statusHead)
			recordPush(t, w, c, task, statusNewHead)
		}

		done := success("Opened the pull request.")
		done.Result.Evidence = nil
		require.NoError(t, w.finish(c, done))
	}

	require.NoError(t, w.s.FinishRun(ctx, w.run.ID), "the coordinator finishes the Run before any pass")

	repo := githost.Repo{Host: "github.com", Path: "kl3inIT/hypomnema"}
	head := statusHead
	merged := false
	h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: statusHead}}
	h.find = func(_ context.Context, f FollowedRequest) (githost.Request, githost.RequestState, error) {
		st := githost.RequestState{Status: githost.RequestOpen, Head: head, Branch: f.Branch}
		if merged {
			st.Status = githost.RequestMerged
		}

		return githost.Request{Repo: repo, Number: 1}, st, nil
	}

	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	assert.Equal(t, []string{"hyp/" + quick.ID}, h.finds, "only the quick Task's branch is looked up")
	require.Len(t, h.posted, 1, "the narrow Task's pull request waits for its review")
	assert.Equal(t, ReviewStatus{
		PullRequest: "https://github.com/kl3inIT/hypomnema/pull/1", Kind: githost.GitHub,
		Request: githost.Request{Repo: repo, Number: 1}, Head: statusHead, State: githost.StatusSuccess,
		Description: "no review needed: quick Task " + quick.ID, TaskID: quick.ID,
	}, h.posted[0])

	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	assert.Len(t, h.posted, 1, "a head read again is not posted again")

	head, h.state.Head = statusNewHead, statusNewHead
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	require.Len(t, h.posted, 2, "a new head of a quick Task's pull request gets its own")
	assert.Equal(t, statusNewHead, h.posted[1].Head)

	merged = true
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	finds := len(h.finds)
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	assert.Len(t, h.finds, finds, "a merged pull request is not looked up again")
}

// Scenario (issue #1279): a repository the control plane holds no token for is not followed: nothing is posted,
// and the status is not tried again.
func TestAnUnfollowedRepositoryGetsNoReviewStatus(t *testing.T) {
	t.Parallel()

	world := newWorld(t)
	ctx := t.Context()
	review := world.tasks(NewTask{Ref: "review", Profile: "reviewer", Spec: reviewSpec + "\nHead: " + statusHead})[0]
	finishReview(world, review.ID, "Verdict: correct\nHead: "+statusHead, nil)

	h := &statusHost{readErr: ErrCannotFollow}
	require.NoError(t, world.s.PostReviewStatuses(ctx, h.host()))
	assert.Empty(t, h.posted)

	require.NoError(t, world.s.PostReviewStatuses(ctx, h.host()))
	assert.Equal(t, 1, h.reads, "an unfollowed repository is not asked again")
}

// reviewStatusVersions are the versions of the migration before issue #1279's and of its own, found by its name: it
// is named by its time until it is numbered right before its merge.
func reviewStatusVersions(t *testing.T) (before, own int64) {
	t.Helper()

	entries, err := fs.ReadDir(migrations, "migrations")
	require.NoError(t, err)

	for _, e := range entries {
		version, err := strconv.ParseInt(strings.SplitN(e.Name(), "_", 2)[0], 10, 64)
		require.NoError(t, err)

		if strings.HasSuffix(e.Name(), "_review_statuses.sql") {
			return before, version
		}

		before = version
	}

	require.FailNow(t, "no review_statuses migration")

	return 0, 0
}

// Scenario (issue #1279): the pull requests open when the control plane takes this change get the status of their
// latest verdict: the migration queues it, and the first pass posts it on a pull request still open at that head.
// An earlier verdict on another head of the same pull request is not posted.
func TestTheMigrationQueuesEachPullRequestsLatestVerdict(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	world := newWorld(t)

	before, own := reviewStatusVersions(t)
	p, err := provider(world.db)
	require.NoError(t, err)

	// Task creation uses today's schema. Only the verdict rows need to predate the migration under test.
	first := world.tasks(NewTask{Ref: "first", Profile: "reviewer", Spec: reviewSpec})[0]
	later := world.tasks(NewTask{Ref: "later", Profile: "reviewer", Spec: reviewSpec})[0]

	_, err = p.DownTo(ctx, before)
	require.NoError(t, err)

	for _, v := range []struct{ task, head, verdict string }{
		{first.ID, statusHead, "incorrect"}, {later.ID, statusNewHead, "correct"},
	} {
		world.advance(time.Minute)
		_, err = world.db.ExecContext(ctx, `INSERT INTO review_verdicts (task_id, pull_request, head_sha, verdict,
			created_at) VALUES (?, ?, ?, ?, ?)`, v.task, reviewPR, v.head, v.verdict, world.clock.now.UnixMilli())
		require.NoError(t, err)
	}

	_, err = p.UpTo(ctx, own)
	require.NoError(t, err)
	_, err = p.Up(ctx)
	require.NoError(t, err)

	h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: statusNewHead}}
	require.NoError(t, world.s.PostReviewStatuses(ctx, h.host()))
	require.Len(t, h.posted, 1)
	assert.Equal(t, githost.StatusSuccess, h.posted[0].State)
	assert.Equal(t, statusNewHead, h.posted[0].Head)
	assert.Equal(t, later.ID, h.posted[0].TaskID)
	assert.Equal(t, 1, h.reads, "only the latest verdict is queued")
}

// recordPush has the running Dispatch of c report that it published sha to task's branch, as the node reports a
// push through publish_branch.
func recordPush(t *testing.T, w *world, c NodeCall, task Task, sha string) {
	t.Helper()

	current := w.task(task.ID)
	require.NoError(t, w.s.RecordPublishedHead(t.Context(), w.again(c),
		PublishedHead{Branch: TaskPushBranch(current.ID, current.PushBranch), SHA: sha}))
}

// quickWorld is a world with a quick Task that succeeded without naming its pull request, in a Run of
// kl3inIT/hypomnema the coordinator finished, having reported pushing heads (statusHead when none is named).
func quickWorld(t *testing.T, heads ...string) (*world, Task) {
	t.Helper()

	w := newWorld(t)
	w.branchHello(w.node.ID, true)
	ctx := t.Context()

	var err error

	w.run, err = w.s.CreateRun(ctx, NewRun{Objective: "Rename it", CreatedBy: "pi", Repo: "kl3inIT/hypomnema"})
	require.NoError(t, err)

	quick := w.tasks(NewTask{Ref: "quick", Profile: "implementer", Kind: "quick", Spec: "rename the setting"})[0]
	_, c := w.start(quick.ID)

	if len(heads) == 0 {
		heads = []string{statusHead}
	}

	for _, sha := range heads {
		recordPush(t, w, c, quick, sha)
	}

	done := success("Opened the pull request.")
	done.Result.Evidence = nil
	require.NoError(t, w.finish(c, done))
	require.NoError(t, w.s.FinishRun(ctx, w.run.ID))

	return w, quick
}

// pullRequestOne is a host whose branch has pull request 1, open at *head, or none while *head is "".
func pullRequestOne(head *string) ReadPullRequest {
	repo := githost.Repo{Host: "github.com", Path: "kl3inIT/hypomnema"}

	return func(_ context.Context, f FollowedRequest) (githost.Request, githost.RequestState, error) {
		if *head == "" {
			return githost.Request{}, githost.RequestState{}, githost.ErrNoRequest
		}

		return githost.Request{Repo: repo, Number: 1},
			githost.RequestState{Status: githost.RequestOpen, Head: *head, Branch: f.Branch}, nil
	}
}

// pushes starts a Dispatch of the Task and has it publish sha to its branch, as the node reports a push; the clock
// moves first, so this Dispatch starts after any before it.
func pushes(t *testing.T, w *world, task Task, sha string) NodeCall {
	t.Helper()

	w.advance(time.Minute)
	_, c := w.start(task.ID)
	recordPush(t, w, c, task, sha)

	return c
}

// Scenario (issue #1279, review round 2): a narrow Task continues the quick Task's pull request from a new Run.
// From then on the heads it pushes need their review: no "no review needed" is posted on them, neither from the
// next lookup nor from one queued before the narrow Task pushed.
func TestAQuickPullRequestContinuedByANarrowTaskNeedsItsReview(t *testing.T) {
	t.Parallel()

	w, quick := quickWorld(t, statusHead, statusNewHead)
	ctx := t.Context()

	head := statusHead
	h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen}, find: pullRequestOne(&head)}
	h.state.Head = head
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	require.Len(t, h.posted, 1, "the quick Task's own head needs no review")

	failing := h.host()
	failing.Post = func(context.Context, ReviewStatus) error { return errors.New("GitHub answered HTTP 502") }
	head, h.state.Head = statusNewHead, statusNewHead
	require.Error(t, w.s.PostReviewStatuses(ctx, failing), "the new head's status is queued, not posted")

	next, err := w.s.CreateRun(ctx, NewRun{Objective: "Fix the rename", CreatedBy: "pi", Repo: "kl3inIT/hypomnema"})
	require.NoError(t, err)
	fix, err := w.s.CreateTasks(ctx, next.ID, []NewTask{{Ref: "fix", Profile: "implementer", Kind: "narrow",
		Spec: "fix the rename's callers", Continues: quick.ID}})
	require.NoError(t, err)
	pushes(t, w, fix[0], statusNewHead)

	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	assert.Len(t, h.posted, 1, "a head the narrow Task pushed gets no \"no review needed\"")

	head, h.state.Head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	assert.Len(t, h.posted, 1)
}

// Scenario (issue #1279, review round 2): a quick Task's pull request whose Task succeeded before the control
// plane took this change is kept by the migration, with the pull request it found, and gets its status.
func TestTheMigrationKeepsAQuickTaskThatSucceededBefore(t *testing.T) {
	t.Parallel()

	w, quick := quickWorld(t)
	ctx := t.Context()

	d, err := w.s.read().LastDispatchOfTask(ctx, quick.ID)
	require.NoError(t, err)

	before, own := reviewStatusVersions(t)
	p, err := provider(w.db)
	require.NoError(t, err)

	_, err = p.DownTo(ctx, before)
	require.NoError(t, err)
	_, err = w.db.ExecContext(ctx, `INSERT INTO pull_request_lookups (dispatch_id, url, since) VALUES (?, ?, ?)`,
		d.ID, "https://github.com/kl3inIT/hypomnema/pull/1", w.clock.now.UnixMilli())
	require.NoError(t, err)

	_, err = p.UpTo(ctx, own)
	require.NoError(t, err)
	_, err = p.Up(ctx)
	require.NoError(t, err)

	head := statusHead
	h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: statusHead}}
	h.find = func(ctx context.Context, f FollowedRequest) (githost.Request, githost.RequestState, error) {
		require.NotNil(t, f.Hint, "the pull request it found is the hint")
		assert.Equal(t, 1, f.Hint.Number)

		return pullRequestOne(&head)(ctx, f)
	}
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	require.Len(t, h.posted, 1)
	assert.Equal(t, "no review needed: quick Task "+quick.ID, h.posted[0].Description)
}

// Scenario (issue #1279, review round 2): a worker opens the quick Task's pull request well after the Task
// succeeded. Its branch is looked up every pass for the first minutes, then less often, for a day: the late pull
// request still gets its status, and a branch that never gets one is let go after the day.
func TestALatePullRequestOfAQuickTaskStillGetsItsStatus(t *testing.T) {
	t.Parallel()

	w, _ := quickWorld(t)
	ctx := t.Context()

	head := ""
	h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: statusHead},
		find: pullRequestOne(&head)}

	for range 5 {
		require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
		w.advance(time.Minute)
	}

	assert.Len(t, h.finds, 5, "looked up every pass at first")

	w.advance(30 * time.Minute)
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	w.advance(time.Minute)
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	assert.Len(t, h.finds, 6, "then less often")

	head = statusHead
	w.advance(20 * time.Minute)
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	require.Len(t, h.posted, 1, "a pull request opened late gets its status")

	other, _ := quickWorld(t)
	none := ""
	g := &statusHost{find: pullRequestOne(&none)}
	other.advance(reviewStatusWindow + time.Minute)
	require.NoError(t, other.s.PostReviewStatuses(ctx, g.host()))
	require.NoError(t, other.s.PostReviewStatuses(ctx, g.host()))
	assert.Empty(t, g.finds, "a branch without one for a day is let go")
}

// Scenario (issue #1279, review round 3): a narrow Task fails, a quick Task continues its pull request and
// succeeds, and the narrow Task is reopened and pushes a new head. Since issue #1977 the quick Task waives nothing
// of the narrow Task's pushed work, so neither head gets "no review needed".
func TestAReopenedNarrowTasksHeadOnAQuickPullRequestNeedsItsReview(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.branchHello(w.node.ID, true)
	ctx := t.Context()

	var err error

	w.run, err = w.s.CreateRun(ctx, NewRun{Objective: "Fix it", CreatedBy: "pi", Repo: "kl3inIT/hypomnema"})
	require.NoError(t, err)

	narrow := w.tasks(NewTask{Ref: "narrow", Profile: "implementer", Kind: "narrow", Spec: "fix the retry"})[0]
	c := pushes(t, w, narrow, "1111111111111111111111111111111111111111")
	require.NoError(t, w.finish(c, Outcome{Class: FailureWorkerError, Result: Result{Summary: "tests failed"}}))
	for w.task(narrow.ID).Status != TaskFailed {
		w.advance(BackoffMax)
		w.failOnce(narrow.ID, FailureWorkerError)
	}

	quick := w.tasks(NewTask{Ref: "quick", Profile: "implementer", Kind: "quick", Spec: "finish the rename",
		Continues: narrow.ID})[0]
	c = pushes(t, w, quick, statusHead)
	done := success("Pushed the rename.")
	done.Result.Evidence = nil
	require.NoError(t, w.finish(c, done))

	head := statusHead
	h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: statusHead},
		find: pullRequestOne(&head)}
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	require.Empty(t, h.posted, "the narrow Task had pushed: the quick Task's head is not waived")

	require.NoError(t, w.s.ReopenTask(ctx, narrow.ID, false))
	pushes(t, w, narrow, statusNewHead)

	head, h.state.Head = statusNewHead, statusNewHead
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	assert.Empty(t, h.posted, "the head the reopened narrow Task pushed gets no \"no review needed\"")
}

// Scenario (issue #1279, review round 3): a narrow Task continues the quick Task's pull request and is canceled
// before it runs. It never pushed: the head is still the quick Task's, and gets its "no review needed".
func TestANarrowTaskCanceledBeforeItRanLeavesTheQuickPullRequestItsStatus(t *testing.T) {
	t.Parallel()

	w, quick := quickWorld(t)
	ctx := t.Context()

	next, err := w.s.CreateRun(ctx, NewRun{Objective: "Fix the rename", CreatedBy: "pi", Repo: "kl3inIT/hypomnema"})
	require.NoError(t, err)
	fix, err := w.s.CreateTasks(ctx, next.ID, []NewTask{{Ref: "fix", Profile: "implementer", Kind: "narrow",
		Spec: "fix the rename's callers", Continues: quick.ID}})
	require.NoError(t, err)
	require.NoError(t, w.s.CancelTask(ctx, fix[0].ID, AddressOwner))

	head := statusHead
	h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: statusHead},
		find: pullRequestOne(&head)}
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	require.Len(t, h.posted, 1)
	assert.Equal(t, "no review needed: quick Task "+quick.ID, h.posted[0].Description)
}

// Scenario (issue #1279, review round 4): on GitLab no Dispatch reports its pushes (publish_branch is GitHub's),
// so no head has a record of the quick Task pushing it. A quick Task succeeded; a quick Task that continues it
// failed; a narrow Task continues that and pushes a new head; the failed quick Task is reopened, starts and is
// canceled before it pushes. The head is the narrow Task's, unreviewed: no "no review needed" is posted on it, nor
// on any head without the quick Task's own push record.
func TestAHeadWithoutTheQuickTasksPushRecordGetsNoNoReviewStatus(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.branchHello(w.node.ID, true)
	ctx := t.Context()

	var err error

	// Enable review status explicitly so this test exercises the missing-push-record guard, not the GitLab default.
	_, err = w.s.AddRepo(ctx, "project", "https://gitlab.com/group/project.git", "", "", "", "", new(true), nil, nil)
	require.NoError(t, err)

	w.run, err = w.s.CreateRun(ctx, NewRun{Objective: "Rename it", CreatedBy: "pi",
		Repo: "https://gitlab.com/group/project.git"})
	require.NoError(t, err)

	first := w.tasks(NewTask{Ref: "first", Profile: "implementer", Kind: "quick", Spec: "rename the setting"})[0]
	w.advance(time.Minute)
	w.succeed(first.ID, "Opened the merge request.")

	again := w.tasks(NewTask{Ref: "again", Profile: "implementer", Kind: "quick", Spec: "rename the rest",
		Continues: first.ID})[0]
	for w.task(again.ID).Status != TaskFailed {
		w.advance(BackoffMax)
		w.failOnce(again.ID, FailureWorkerError)
	}

	narrow := w.tasks(NewTask{Ref: "narrow", Profile: "implementer", Kind: "narrow", Spec: "fix the callers",
		Continues: again.ID})[0]
	w.advance(time.Minute)
	w.succeed(narrow.ID, "Pushed the fix.")

	require.NoError(t, w.s.ReopenTask(ctx, again.ID, false))
	w.advance(time.Minute)
	w.start(again.ID)
	require.NoError(t, w.s.CancelTask(ctx, again.ID, AddressOwner))

	repo := githost.Repo{Host: "gitlab.com", Path: "group/project"}
	h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: statusNewHead}}
	h.find = func(_ context.Context, f FollowedRequest) (githost.Request, githost.RequestState, error) {
		return githost.Request{Repo: repo, Number: 7},
			githost.RequestState{Status: githost.RequestOpen, Head: statusNewHead, Branch: f.Branch}, nil
	}
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	assert.Empty(t, h.posted, "a head no quick Task reported pushing gets no automatic status")
}

// Scenario (issue #1977): a narrow Task pushes a head to its branch, then a quick Task continues the pull request
// (to fix CI) and pushes another. The quick Task waives nothing it continues: its head gets no "no review needed",
// neither from the follower nor from the GitHub delivery, which makes it pending until a reviewer passes.
func TestAQuickTaskContinuingANarrowTaskDoesNotWaiveItsReview(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.branchHello(w.node.ID, true)
	ctx := t.Context()

	var err error

	w.run, err = w.s.CreateRun(ctx, NewRun{Objective: "Fix it", CreatedBy: "pi", Repo: "kl3inIT/hypomnema"})
	require.NoError(t, err)

	narrow := w.tasks(NewTask{Ref: "narrow", Profile: "implementer", Kind: "narrow", Spec: "fix the retry"})[0]
	c := pushes(t, w, narrow, "1111111111111111111111111111111111111111")
	require.NoError(t, w.finish(c, success("Opened the pull request.")))

	quick := w.tasks(NewTask{Ref: "quick", Profile: "implementer", Kind: "quick", Spec: "fix CI",
		Continues: narrow.ID})[0]
	c = pushes(t, w, quick, statusHead)
	done := success("Fixed CI.")
	done.Result.Evidence = nil
	require.NoError(t, w.finish(c, done))
	require.NoError(t, w.s.FinishRun(ctx, w.run.ID))

	head := statusHead
	h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: statusHead},
		find: pullRequestOne(&head)}
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	assert.Empty(t, h.posted, "the quick Task's head is not waived: the narrow Task's work is unreviewed")

	branch := TaskPushBranch(narrow.ID, w.task(narrow.ID).PushBranch)
	pr := githost.Request{Repo: githost.Repo{Host: "github.com", Path: "kl3inIT/hypomnema"}, Number: 1}
	require.NoError(t, w.s.ObserveGitHubReviewHead(ctx, pr, ReviewHead{Branch: branch, SHA: statusHead}))
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	require.Len(t, h.posted, 1)
	assert.Equal(t, githost.StatusPending, h.posted[0].State)
	assert.Equal(t, "waiting for review", h.posted[0].Description)
}

func migrationVersions(t *testing.T, suffix string) (before, own int64) {
	t.Helper()

	entries, err := fs.ReadDir(migrations, "migrations")
	require.NoError(t, err)

	for _, e := range entries {
		version, err := strconv.ParseInt(strings.SplitN(e.Name(), "_", 2)[0], 10, 64)
		require.NoError(t, err)

		if strings.HasSuffix(e.Name(), suffix) {
			return before, version
		}

		before = version
	}

	require.FailNowf(t, "missing migration", "no migration with suffix %s", suffix)

	return 0, 0
}

// Scenario (issue #2265): review commit status posting is configured per repository, on by default for GitHub and
// off by default for GitLab. When off, reviews still run and record their verdict, while no commit status is posted;
// turning it on for a GitLab repository posts the status; turning it off for a GitHub repository posts none.
func TestRepoReviewStatusControlsPosting(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	w := newWorld(t)

	_, err := w.s.AddGitHost(ctx, "gitlab.company.example", githost.GitLab)
	require.NoError(t, err)

	infra, err := w.s.AddRepo(ctx, "infra", "https://gitlab.company.example/mobility/infrastructure", "", "", "", "",
		nil, nil, nil)
	require.NoError(t, err)
	assert.False(t, infra.ReviewStatus, "GitLab repositories default to review status off")

	glMR := "https://gitlab.company.example/mobility/infrastructure/-/merge_requests/49"
	glReview := w.tasks(NewTask{Ref: "gl-review", Profile: "reviewer",
		Spec: "Review merge request: " + glMR + "\nHead: " + statusHead})[0]
	finishReview(w, glReview.ID, "Verdict: correct\nHead: "+statusHead+"\nEvidence: test-verified", nil)

	h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: statusHead}}
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	assert.Empty(t, h.posted, "a GitLab repo with default review_status=off posts no commit status")
	assert.Zero(t, h.reads, "no host read is made when review_status is off")

	// The verdict was still recorded in review_verdicts: a second review of the same head is refused.
	_, err = w.s.CreateTasks(ctx, w.run.ID, []NewTask{{
		Ref: "gl-dup", Profile: "reviewer",
		Spec: "Review merge request: " + glMR + "\nHead: " + statusHead,
	}})
	require.ErrorIs(t, err, ErrConflict, "the verdict is recorded even when commit status posting is off")

	// Turning review_status on for the GitLab repository posts on the next reviewed head.
	infraOn, err := w.s.AddRepo(ctx, "infra", "https://gitlab.company.example/mobility/infrastructure",
		"", "", "", "", new(true), nil, nil)
	require.NoError(t, err)
	assert.True(t, infraOn.ReviewStatus)

	glReview2 := w.tasks(NewTask{Ref: "gl-review-2", Profile: "reviewer",
		Spec: "Review merge request: " + glMR + "\nHead: " + statusNewHead})[0]
	finishReview(w, glReview2.ID, "Verdict: correct\nHead: "+statusNewHead+"\nEvidence: test-verified", nil)

	h.state.Head = statusNewHead
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	require.Len(t, h.posted, 1, "a GitLab repo with review_status=on posts its commit status")
	assert.Equal(t, githost.GitLab, h.posted[0].Kind)
	assert.Equal(t, statusNewHead, h.posted[0].Head)
	assert.Equal(t, githost.StatusSuccess, h.posted[0].State)

	// GitHub defaults to on and still posts.
	hyp, err := w.s.AddRepo(ctx, "hypomnema", "kl3inIT/hypomnema", "", "", "", "", nil, nil, nil)
	require.NoError(t, err)
	assert.True(t, hyp.ReviewStatus, "GitHub repositories default to review status on")

	ghPR := "https://github.com/kl3inIT/hypomnema/pull/10"
	ghReview := w.tasks(NewTask{Ref: "gh-review", Profile: "reviewer",
		Spec: "Review pull request: " + ghPR + "\nHead: " + statusHead})[0]
	finishReview(w, ghReview.ID, "Verdict: correct\nHead: "+statusHead+"\nEvidence: test-verified", nil)

	h.state.Head = statusHead
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	require.Len(t, h.posted, 2, "a GitHub repo with default review_status=on posts its commit status")
	assert.Equal(t, githost.GitHub, h.posted[1].Kind)
	assert.Equal(t, githost.StatusSuccess, h.posted[1].State)

	// Turning review_status off on GitHub stops both webhook and verdict statuses while keeping the verdict.
	hypOff, err := w.s.AddRepo(ctx, "hypomnema", "kl3inIT/hypomnema", "", "", "", "", new(false), nil, nil)
	require.NoError(t, err)
	assert.False(t, hypOff.ReviewStatus)

	prReq := githost.Request{Repo: githost.Repo{Host: "github.com", Path: "kl3inIT/hypomnema"}, Number: 10}
	require.NoError(t, w.s.ObserveGitHubReviewHead(ctx, prReq, ReviewHead{Branch: "feat", SHA: statusNewHead}))
	ghReview2 := w.tasks(NewTask{Ref: "gh-review-2", Profile: "reviewer",
		Spec: "Review pull request: " + ghPR + "\nHead: " + statusNewHead})[0]
	finishReview(w, ghReview2.ID, "Verdict: correct\nHead: "+statusNewHead+"\nEvidence: test-verified", nil)

	h.state.Head = statusNewHead
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	assert.Len(t, h.posted, 2, "a GitHub repo with review_status=off posts no commit status")

	_, err = w.s.CreateTasks(ctx, w.run.ID, []NewTask{{
		Ref: "gh-dup", Profile: "reviewer",
		Spec: "Review pull request: " + ghPR + "\nHead: " + statusNewHead,
	}})
	require.ErrorIs(t, err, ErrConflict, "the verdict is still recorded when GitHub review_status is off")
}

// Scenario (issue #2265): the migration adding repos.review_status leaves existing GitHub rows on and sets existing
// GitLab rows (both gitlab.com and declared self-hosted GitLab servers) off.
func TestRepoReviewStatusMigrationSetsGitLabOffAndGitHubOn(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	w := newWorld(t)

	before, own := migrationVersions(t, "_repo_review_status.sql")
	p, err := provider(w.db)
	require.NoError(t, err)

	_, err = p.DownTo(ctx, before)
	require.NoError(t, err)

	now := w.clock.now.UnixMilli()
	_, err = w.db.ExecContext(ctx, `INSERT INTO git_hosts (host, kind, created_at) VALUES
		('gitlab.company.example', 'gitlab', ?),
		('github.company.example', 'github', ?)`, now, now)
	require.NoError(t, err)

	_, err = w.db.ExecContext(ctx, `INSERT INTO repos (name, host, path, created_at) VALUES
		('gh-default', 'github.com', 'kl3inIT/hypomnema', ?),
		('gh-enterprise', 'github.company.example', 'team/app', ?),
		('gl-default', 'gitlab.com', 'group/app', ?),
		('gl-company', 'gitlab.company.example', 'mobility/infrastructure', ?)`, now, now, now, now)
	require.NoError(t, err)

	_, err = p.UpTo(ctx, own)
	require.NoError(t, err)
	_, err = p.Up(ctx)
	require.NoError(t, err)

	repos, err := w.s.ListRepos(ctx)
	require.NoError(t, err)

	got := make(map[string]bool, len(repos))
	for _, r := range repos {
		got[r.Name] = r.ReviewStatus
		assert.False(t, r.GitLabReviewComments, "existing repositories get no GitLab review comments (issue #2930)")
	}

	assert.Equal(t, map[string]bool{
		"gh-default":    true,
		"gh-enterprise": true,
		"gl-default":    false,
		"gl-company":    false,
	}, got)
}

// Scenario (issue #2284): two registered names for the same repository (including case-insensitive path matching)
// with different review_status settings fail closed: when any alias has review_status off (e.g. a=on, z=off),
// no commit status is queued or posted. Turning every alias on resumes posting.
func TestRepoReviewStatusAliasesFailClosed(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	w := newWorld(t)

	_, err := w.s.AddRepo(ctx, "a", "kl3inIT/hypomnema", "", "", "", "", new(true), nil, nil)
	require.NoError(t, err)
	_, err = w.s.AddRepo(ctx, "z", "kl3init/HYPOMNEMA", "", "", "", "", new(false), nil, nil)
	require.NoError(t, err)

	ghPR := "https://github.com/kl3inIT/hypomnema/pull/10"
	prReq := githost.Request{Repo: githost.Repo{Host: "github.com", Path: "kl3inIT/hypomnema"}, Number: 10}
	require.NoError(t, w.s.ObserveGitHubReviewHead(ctx, prReq, ReviewHead{Branch: "feat", SHA: statusHead}))

	review := w.tasks(NewTask{Ref: "review", Profile: "reviewer",
		Spec: "Review pull request: " + ghPR + "\nHead: " + statusHead})[0]
	finishReview(w, review.ID, "Verdict: correct\nHead: "+statusHead+"\nEvidence: test-verified", nil)

	h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: statusHead}}
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	assert.Empty(t, h.posted, "an alias with review_status=off disables posting even when an earlier name is on")
	assert.Zero(t, h.reads, "no host read is made when an alias disables review_status")

	// Turning the second alias on enables posting again.
	_, err = w.s.AddRepo(ctx, "z", "kl3init/HYPOMNEMA", "", "", "", "", new(true), nil, nil)
	require.NoError(t, err)

	review2 := w.tasks(NewTask{Ref: "review-2", Profile: "reviewer",
		Spec: "Review pull request: " + ghPR + "\nHead: " + statusNewHead})[0]
	finishReview(w, review2.ID, "Verdict: correct\nHead: "+statusNewHead+"\nEvidence: test-verified", nil)

	h.state.Head = statusNewHead
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	require.Len(t, h.posted, 1, "posting resumes once every alias has review_status=on")
	assert.Equal(t, statusNewHead, h.posted[0].Head)
	assert.Equal(t, githost.StatusSuccess, h.posted[0].State)
}

// Scenario (issue #2284): on a GitLab repository with review_status turned on by hand, turning the switch off
// while host.Read is in flight skips host.Post and marks the queued status unfollowed.
func TestRepoReviewStatusDisableDuringReadSkipsPost(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	w := newWorld(t)

	_, err := w.s.AddGitHost(ctx, "gitlab.company.example", githost.GitLab)
	require.NoError(t, err)

	_, err = w.s.AddRepo(ctx, "infra", "https://gitlab.company.example/mobility/infrastructure",
		"", "", "", "", new(true), nil, nil)
	require.NoError(t, err)

	glMR := "https://gitlab.company.example/mobility/infrastructure/-/merge_requests/49"
	review := w.tasks(NewTask{Ref: "gl-review", Profile: "reviewer",
		Spec: "Review merge request: " + glMR + "\nHead: " + statusHead})[0]
	finishReview(w, review.ID, "Verdict: correct\nHead: "+statusHead+"\nEvidence: test-verified", nil)

	var reads int
	var posted []ReviewStatus

	host := ReviewStatusHost{
		Read: func(readCtx context.Context, _ githost.Kind, _ githost.Request) (githost.RequestState, error) {
			reads++
			// Simulate the owner saving Off while the merge request read is in flight.
			_, disableErr := w.s.AddRepo(readCtx, "infra", "https://gitlab.company.example/mobility/infrastructure",
				"", "", "", "", new(false), nil, nil)
			require.NoError(t, disableErr)

			return githost.RequestState{Status: githost.RequestOpen, Head: statusHead}, nil
		},
		Post: func(_ context.Context, s ReviewStatus) error {
			posted = append(posted, s)

			return nil
		},
	}

	require.NoError(t, w.s.PostReviewStatuses(ctx, host))
	assert.Equal(t, 1, reads, "the host read ran before the switch was turned off")
	assert.Empty(t, posted, "re-reading review_status before host.Post skips posting")

	require.NoError(t, w.s.PostReviewStatuses(ctx, host))
	assert.Equal(t, 1, reads, "the unfollowed status is not retried on the next pass")
	assert.Empty(t, posted)
}

// Scenario (issue #2419): an outside PR has a live review on head A when a delivery for current head B arrives,
// and both the initial head read and the reread fail (e.g. GitHub returns 503 twice). Head B still gets a pending
// status queued (failing closed) without canceling or superseding head A's live review.
func TestDoubleHeadReadFailureQueuesPendingStatusWithoutSuperseding(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	w := newWorld(t)

	_, err := w.s.AddRepo(ctx, "hypomnema", "kl3inIT/hypomnema", "", "", "", "", new(true), nil, nil)
	require.NoError(t, err)

	prReq := githost.Request{Repo: githost.Repo{Host: "github.com", Path: "kl3inIT/hypomnema"}, Number: 42}
	require.NoError(t, w.s.ObserveGitHubReviewHead(ctx, prReq, ReviewHead{
		Branch: "docs/faster",
		SHA:    statusHead,
		Current: func(context.Context) (string, error) {
			return statusHead, nil
		},
	}))

	h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Branch: "docs/faster", Head: statusHead}}
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	require.Len(t, h.posted, 1)
	reviewA := h.posted[0].TaskID
	require.NotEmpty(t, reviewA, "head A has a live reviewer Task")

	var reads int
	err = w.s.ObserveGitHubReviewHead(ctx, prReq, ReviewHead{
		Branch: "docs/faster",
		SHA:    statusNewHead,
		Current: func(context.Context) (string, error) {
			reads++

			return "", errors.New("503 service unavailable")
		},
	})
	require.ErrorIs(t, err, errNewerReview)
	assert.Equal(t, 2, reads, "both the initial read and the reread were attempted")

	// Head A's live review must not be canceled or superseded.
	taskA, err := w.s.GetTask(ctx, reviewA)
	require.NoError(t, err)
	assert.NotEqual(t, TaskCanceled, taskA.Status)
	assert.Nil(t, taskA.CancelRequestedAt)

	// Head B must still receive a pending status so it cannot merge unreviewed.
	h.state.Head = statusNewHead
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	require.Len(t, h.posted, 2, "head B gets a pending status queued even when both reads fail")
	assert.Equal(t, statusNewHead, h.posted[1].Head)
	assert.Equal(t, githost.StatusPending, h.posted[1].State)
	assert.Equal(t, "waiting for review: none could start", h.posted[1].Description)
}

// Scenario (issue #2837): a correct verdict's coordinator wake waits until hypomnema/review = success is posted at
// that head, or until posting fails or records why the status could not be posted.
func TestCorrectVerdictWakeWaitsForReviewStatusPost(t *testing.T) {
	t.Parallel()

	t.Run("wakes only after success status is posted", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		w := newWorld(t)
		chat, err := w.s.CreateChat(ctx, "", "Review a PR")
		require.NoError(t, err)
		w.run, err = w.s.CreateRun(ctx, NewRun{Objective: "Review a PR", CreatedBy: "pi", ChatID: chat.ID})
		require.NoError(t, err)

		review := w.tasks(NewTask{Ref: "review", Profile: "reviewer", Spec: reviewSpec + "\nHead: " + statusHead})[0]
		finishReview(w, review.ID, "Verdict: correct\nHead: "+statusHead+
			"\nMergeable: MERGEABLE\nMerge state: CLEAN\nChecks: PASSING\nEvidence: test-verified", nil)

		added, err := w.s.WakeChats(ctx)
		require.NoError(t, err)
		assert.Zero(t, added, "correct verdict must not wake coordinator before hypomnema/review is posted")
		wakes, err := w.s.Undelivered(ctx, chat.ID)
		require.NoError(t, err)
		assert.Empty(t, wakes)

		h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: statusHead}}
		require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
		require.Len(t, h.posted, 1)
		assert.Equal(t, githost.StatusSuccess, h.posted[0].State)
		assert.Equal(t, statusHead, h.posted[0].Head)

		added, err = w.s.WakeChats(ctx)
		require.NoError(t, err)
		assert.Equal(t, 1, added)
		wakes, err = w.s.Undelivered(ctx, chat.ID)
		require.NoError(t, err)
		require.Len(t, wakes, 1)
		assert.Contains(t, wakes[0].Text, "Review Task "+review.ID+" of run "+w.run.ID+": correct on "+reviewPR)
		assert.Contains(t, wakes[0].Text, "mergeable: MERGEABLE, merge state: CLEAN, required checks: PASSING")

		// A later pass does not wake a second time.
		require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
		added, err = w.s.WakeChats(ctx)
		require.NoError(t, err)
		assert.Zero(t, added)
	})

	t.Run("post failure still wakes saying why and does not double-wake on retry", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		w := newWorld(t)
		chat, err := w.s.CreateChat(ctx, "", "Review a PR")
		require.NoError(t, err)
		w.run, err = w.s.CreateRun(ctx, NewRun{Objective: "Review a PR", CreatedBy: "pi", ChatID: chat.ID})
		require.NoError(t, err)

		review := w.tasks(NewTask{Ref: "review", Profile: "reviewer", Spec: reviewSpec + "\nHead: " + statusHead})[0]
		finishReview(w, review.ID, "Verdict: correct\nHead: "+statusHead+
			"\nMergeable: MERGEABLE\nMerge state: CLEAN\nChecks: PASSING\nEvidence: test-verified", nil)

		added, err := w.s.WakeChats(ctx)
		require.NoError(t, err)
		assert.Zero(t, added)

		h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: statusHead}}
		failing := h.host()
		failing.Post = func(context.Context, ReviewStatus) error {
			return errors.New("github 503 service unavailable")
		}

		require.Error(t, w.s.PostReviewStatuses(ctx, failing))
		added, err = w.s.WakeChats(ctx)
		require.NoError(t, err)
		assert.Equal(t, 1, added, "a post failure still wakes the coordinator")
		wakes, err := w.s.Undelivered(ctx, chat.ID)
		require.NoError(t, err)
		require.Len(t, wakes, 1)
		assert.Contains(t, wakes[0].Text, "Review Task "+review.ID+" of run "+w.run.ID+": correct on "+reviewPR)
		assert.Contains(t, wakes[0].Text, "github 503 service unavailable")

		// A second failure and a later successful retry do not emit duplicate wakes.
		require.Error(t, w.s.PostReviewStatuses(ctx, failing))
		added, err = w.s.WakeChats(ctx)
		require.NoError(t, err)
		assert.Zero(t, added)

		require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
		require.Len(t, h.posted, 1)
		assert.Equal(t, githost.StatusSuccess, h.posted[0].State)
		added, err = w.s.WakeChats(ctx)
		require.NoError(t, err)
		assert.Zero(t, added)
	})

	t.Run("unpostable outcome wakes saying why", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		w := newWorld(t)
		chat, err := w.s.CreateChat(ctx, "", "Review a PR")
		require.NoError(t, err)
		w.run, err = w.s.CreateRun(ctx, NewRun{Objective: "Review a PR", CreatedBy: "pi", ChatID: chat.ID})
		require.NoError(t, err)

		review := w.tasks(NewTask{Ref: "review", Profile: "reviewer", Spec: reviewSpec + "\nHead: " + statusHead})[0]
		finishReview(w, review.ID, "Verdict: correct\nHead: "+statusHead+
			"\nMergeable: MERGEABLE\nMerge state: CLEAN\nChecks: PASSING\nEvidence: test-verified", nil)

		h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: statusNewHead}}
		require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
		assert.Empty(t, h.posted)

		added, err := w.s.WakeChats(ctx)
		require.NoError(t, err)
		assert.Equal(t, 1, added)
		wakes, err := w.s.Undelivered(ctx, chat.ID)
		require.NoError(t, err)
		require.Len(t, wakes, 1)
		assert.Contains(t, wakes[0].Text, "Review Task "+review.ID+" of run "+w.run.ID+": correct on "+reviewPR)
		assert.Contains(t, wakes[0].Text, "moved")
	})

	t.Run("disabled review status wakes immediately", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		w := newWorld(t)
		_, err := w.s.AddRepo(ctx, "repo", "owner/repo", "", "", "", "", new(false), nil, nil)
		require.NoError(t, err)

		chat, err := w.s.CreateChat(ctx, "", "Review a PR")
		require.NoError(t, err)
		w.run, err = w.s.CreateRun(ctx, NewRun{Objective: "Review a PR", CreatedBy: "pi", ChatID: chat.ID})
		require.NoError(t, err)

		review := w.tasks(NewTask{Ref: "review", Profile: "reviewer", Spec: reviewSpec + "\nHead: " + statusHead})[0]
		finishReview(w, review.ID, "Verdict: correct\nHead: "+statusHead+
			"\nMergeable: MERGEABLE\nMerge state: CLEAN\nChecks: PASSING\nEvidence: test-verified", nil)

		added, err := w.s.WakeChats(ctx)
		require.NoError(t, err)
		assert.Equal(t, 1, added, "when review_status is off, no status is queued so the wake goes out at once")
	})

	t.Run("same reviewer task completing later on another head keeps original correct wake", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		w := newWorld(t)
		chat, err := w.s.CreateChat(ctx, "", "Review a PR")
		require.NoError(t, err)
		w.run, err = w.s.CreateRun(ctx, NewRun{Objective: "Review a PR", CreatedBy: "pi", ChatID: chat.ID})
		require.NoError(t, err)

		review := w.tasks(NewTask{Ref: "review", Profile: "reviewer", Spec: reviewSpec + "\nHead: " + statusHead})[0]
		finishReview(w, review.ID, "Verdict: correct\nHead: "+statusHead+
			"\nMergeable: MERGEABLE\nMerge state: CLEAN\nChecks: PASSING\nEvidence: test-verified", nil)

		// Follow up the same reviewer Task and complete with incorrect on a newer head before statusHead is processed.
		w.advance(time.Minute)
		_, err = w.s.FollowUpTask(ctx, review.ID, AddressCoordinator, "Review the new head "+statusNewHead)
		require.NoError(t, err)
		finishReview(w, review.ID, "Verdict: incorrect\nHead: "+statusNewHead+
			"\nMergeable: MERGEABLE\nMerge state: CLEAN\nChecks: PASSING\nEvidence: test-verified", nil)

		// Drain the immediate incorrect wake from head B so we isolate head A's deferred wake.
		_, err = w.s.WakeChats(ctx)
		require.NoError(t, err)
		require.NoError(t, w.s.MarkDelivered(ctx, chat.ID, 1<<40))

		h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: statusNewHead}}
		require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))

		added, err := w.s.WakeChats(ctx)
		require.NoError(t, err)
		assert.Equal(t, 1, added)
		wakes, err := w.s.Undelivered(ctx, chat.ID)
		require.NoError(t, err)
		require.Len(t, wakes, 1)
		assert.Contains(t, wakes[0].Text, "Review Task "+review.ID+" of run "+w.run.ID+": correct on "+reviewPR)
		assert.Contains(t, wakes[0].Text, "moved")
		assert.NotContains(t, wakes[0].Text, ": incorrect on ")
	})

	t.Run("suppressed events do not starve WakeChats scan limit", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		w := newWorld(t)
		chat, err := w.s.CreateChat(ctx, "", "Review many PRs")
		require.NoError(t, err)
		w.run, err = w.s.CreateRun(ctx, NewRun{Objective: "Review many PRs", CreatedBy: "pi", ChatID: chat.ID})
		require.NoError(t, err)

		task := w.tasks(NewTask{Ref: "review", Profile: "reviewer", Spec: reviewSpec + "\nHead: " + statusHead})[0]
		now := w.clock.now.UnixMilli()
		for range wakeScan {
			_, err = w.db.ExecContext(ctx,
				`INSERT INTO events (kind, run_id, task_id, payload, created_at) VALUES (?, ?, ?, ?, ?)`,
				string(EventTaskStatus), w.run.ID, task.ID,
				`{"to":"succeeded","review_status_pending":true}`, now)
			require.NoError(t, err)
		}
		_, err = w.db.ExecContext(ctx,
			`INSERT INTO events (kind, run_id, task_id, payload, created_at) VALUES (?, ?, ?, ?, ?)`,
			string(EventEscalation), w.run.ID, task.ID,
			`{"kind":"review_status","pull_request":"`+reviewPR+`","head":"`+statusHead+`","outcome":"posted"}`, now)
		require.NoError(t, err)

		added, err := w.s.WakeChats(ctx)
		require.NoError(t, err)
		assert.Equal(t, 1, added, "suppressed review_status_pending events must not fill WakeChats' scan limit")
	})
}
