package orchestration

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// The scenarios of issue #2804: a reviewed pull request stalled when (A) the fix round succeeded without pushing a
// new commit (vmap-cdp !207, !206), or (B) the author Task was canceled or failed after a correct verdict (vmap-cdp
// !204, both while green and when it later conflicted with main).

const evidenceMissingFinding = "Verdict: incorrect\nHead: " + firstHead +
	"\n[P1] evidence missing: run e2e and put the output in the MR Verification section."

// enableCrossVendorReviewer adds a codex reviewer provider and node so control-plane-created reviewer Tasks (with
// review_of) can be dispatched and finished in tests.
func (w *reviewWorld) enableCrossVendorReviewer() Node {
	w.t.Helper()
	w.branchHello(w.node.ID, true)
	_, err := w.s.Profiles().AddProviderModels(w.t.Context(), "codex-subscription", []string{"gpt-6.2-sol"})
	require.NoError(w.t, err)
	w.gatewayAccount("codex")

	return w.addNode("node_review", 4, "codex")
}

// finishCrossVendorReview dispatches and finishes a control-plane-created reviewer Task on reviewerNode.
func (w *reviewWorld) finishCrossVendorReview(reviewerNode Node, taskID, summary string) {
	w.t.Helper()
	w.alive(reviewerNode)
	dispatches := w.schedule().Created
	require.Len(w.t, dispatches, 1)
	require.Equal(w.t, taskID, w.dispatchOf(dispatches[0]).TaskID)
	outcome := success(summary)
	outcome.Result.Evidence = nil
	require.NoError(w.t, w.finish(w.begin(dispatches[0]), outcome))
}

// finishFollowUpReview runs the follow-up sent to review Task id and ends it with summary.
func (w *reviewWorld) finishFollowUpReview(id, summary string) {
	w.t.Helper()

	next, err := w.create(id, DispatchSpec{Continue: true})
	require.NoError(w.t, err)
	acc, err := w.s.AcceptDispatch(w.t.Context(), w.call(next, 0))
	require.NoError(w.t, err)
	call := w.call(next, acc.Epoch)
	require.NoError(w.t, w.s.ReportStarted(w.t.Context(), call, "pid:43@2", "sess_1"))

	outcome := success(summary)
	outcome.Result.Evidence = nil
	require.NoError(w.t, w.finish(call, outcome))
}

// Scenario (issue #2804, vmap-cdp !207 / !206): a review finds the pull request incorrect for missing evidence; the
// fix-round Task runs what was missing, updates the pull request's Verification section without pushing a new commit,
// and succeeds. The control plane sends the review Task one same-head follow-up itself (the review reference's step
// 6: a new review Task of that head is refused), saying the head is unchanged and giving the author's answer, and
// never doubles it on a second read or after a restart. The re-review counts as a review round.
func TestFixRoundWithoutPushGetsOneSameHeadRereview(t *testing.T) {
	t.Parallel()

	const answer = "Ran e2e and wrote the result into the pull request's Verification section; no push needed."

	fixRound := func(t *testing.T, w *reviewWorld, author Task) Task {
		t.Helper()

		w.branchHello(w.node.ID, true)
		w.pr = green(firstHead, "")
		w.pr.Branch = TaskPushBranch(author.ID, "")
		w.follow()

		fixes := w.continuations(author.ID)
		require.Len(t, fixes, 1, "one fix round")

		w.advance(time.Minute)
		_, c := w.start(fixes[0].ID)
		require.NoError(t, w.s.RecordPublishedPRBody(t.Context(), w.again(c), PublishedPRBody{
			PullRequest: startedPR,
			SHA256:      githost.BodySHA256(answer),
			UpdatedAt:   "2026-11-07T09:01:00Z",
		}))
		require.NoError(t, w.finish(c, withPR(success(answer), startedPR)))

		return fixes[0]
	}

	t.Run("rereview passes and moves to auto-merge", func(t *testing.T) {
		t.Parallel()

		w := newReviewWorld(t)
		author := w.author("narrow", "Add the push retry guard.")
		firstReview := w.verdict(firstHead, evidenceMissingFinding)
		fix := fixRound(t, w, author)

		w.drainWakes()
		w.follow()

		assert.Len(t, w.reviews(), 1, "no new review Task: a head gets one verdict")

		notes := w.followUps(firstReview.ID)
		require.Len(t, notes, 1, "one same-head follow-up on the review Task")
		assert.Contains(t, notes[0].Note, "head is unchanged")
		assert.Contains(t, notes[0].Note, "description/Verification")
		assert.Contains(t, notes[0].Note, "## The author's answer (Task "+fix.ID+")\n\n"+answer)
		assert.Empty(t, w.followUps(fix.ID), "no auto-merge follow-up while the head's verdict is incorrect")

		wakes := undeliveredWakes(t, w.world, w.chat)
		require.Len(t, wakes, 1)
		assert.Contains(t, wakes[0], firstReview.ID)

		// A second read and a restart never double the re-review.
		w.follow()
		w.followWith(w.restarted())
		assert.Len(t, w.followUps(firstReview.ID), 1, "no duplicate same-head follow-up")

		// Its verdict replaces the first at the same head, and the head moves on to auto-merge.
		w.advance(time.Minute)
		w.finishFollowUpReview(firstReview.ID, "Verdict: correct\nHead: "+firstHead+"\nEvidence: test-verified")
		w.follow()
		assert.Len(t, w.followUps(fix.ID), 1, "a correct re-review moves on to the auto-merge follow-up")
	})

	t.Run("rereview counts toward the review round limit", func(t *testing.T) {
		t.Parallel()

		w := newReviewWorld(t)
		author := w.author("narrow", "Add the push retry guard.")

		// Round 1 ended incorrect on secondHead; the author pushed firstHead and round 2 ended incorrect there.
		w.verdict(secondHead, "Verdict: incorrect\nHead: "+secondHead+"\n[P1] missing guard.")
		w.advance(time.Minute)
		review := w.verdict(firstHead, evidenceMissingFinding)
		fixRound(t, w, author)

		w.follow()
		require.Len(t, w.followUps(review.ID), 1, "two rounds so far: the re-review is the third")

		w.advance(time.Minute)
		w.finishFollowUpReview(review.ID, evidenceMissingFinding)

		// Three rounds ended incorrect: the owner's Inbox holds the review limit item and nothing more is started.
		items, err := w.s.read().OpenReviewStallTodosOfRun(t.Context(), w.run.ID)
		require.NoError(t, err)
		assert.Len(t, items, 1, "the re-review counted as round 3 toward the review round limit")

		w.follow()
		assert.Len(t, w.followUps(review.ID), 1, "no second re-review of that head")
		assert.Len(t, w.continuations(author.ID), 1, "no automatic fix past the limit")
	})
}

// Scenario (issue #2804): a fix round that did push a new head keeps today's behavior: one review of the new head
// only, no same-head re-review of the old head.
func TestFixRoundThatPushesGetsNewHeadReviewOnly(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	w.enableCrossVendorReviewer()
	author := w.author("narrow", "Add the push retry guard.")
	w.verdict(firstHead, fixFinding)

	w.pr = green(firstHead, "")
	w.pr.Branch = TaskPushBranch(author.ID, "")
	w.follow()

	fixes := w.continuations(author.ID)
	require.Len(t, fixes, 1)
	fix := fixes[0]

	w.advance(time.Minute)
	_, c := w.start(fix.ID)
	require.NoError(t, w.finish(c, withPR(success("Pushed the fix to the branch."), startedPR)))

	w.pr = green(secondHead, "")
	w.pr.Branch = TaskPushBranch(author.ID, "")
	w.follow()

	reviews := w.reviews()
	require.Len(t, reviews, 2, "one review of the new head")
	assert.Contains(t, reviews[1].Spec, "Head: "+secondHead)
	assert.NotContains(t, reviews[1].Spec, "head is unchanged")
}

// Scenario (issue #2804, vmap-cdp !204): the pull request has a correct verdict and green CI, with auto-merge off,
// and the author Task was canceled or failed. The control plane does not re-run the canceled/failed Task; it wakes
// the coordinator once that the pull request is ready to merge. A canceled/failed author with no verdict or while
// another Task pushes or a review is underway gets nothing.
func TestCorrectGreenHeadWithCanceledOrFailedAuthorWakesCoordinatorOnce(t *testing.T) {
	t.Parallel()

	for _, status := range []string{"canceled", "failed"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()

			w := newReviewWorld(t)
			reviewNode := w.enableCrossVendorReviewer()
			author := w.author("narrow", "Add the push retry guard.\n\nDo not merge and do not turn on auto-merge.")
			w.pr = green(firstHead, "")
			w.pr.Branch = TaskPushBranch(author.ID, "")
			w.follow()

			reviews := w.reviews()
			require.Len(t, reviews, 1)
			review := reviews[0]
			w.advance(time.Minute)
			w.finishCrossVendorReview(reviewNode, review.ID, "Verdict: correct\nHead: "+firstHead+"\nEvidence: test-verified")

			// Reopen the author via a follow-up, then cancel or fail it before the next pass.
			_, err := w.s.FollowUpTask(t.Context(), author.ID, AddressCoordinator, "Check one more thing.")
			require.NoError(t, err)
			if status == "canceled" {
				require.NoError(t, w.s.CancelTask(t.Context(), author.ID, AddressCoordinator))
				assert.Equal(t, TaskCanceled, w.task(author.ID).Status)
			} else {
				for w.task(author.ID).Status != TaskFailed {
					w.advance(time.Hour)
					_, c := w.start(author.ID)
					require.NoError(t, w.finish(c, Outcome{
						Class:  FailureWorkerError,
						Result: Result{Summary: "worker exited"},
					}))
				}
				assert.Equal(t, TaskFailed, w.task(author.ID).Status)
			}

			// Post the queued correct review status before the follower pass emits ready_to_merge (issue #2837).
			h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: firstHead}}
			require.NoError(t, w.s.PostReviewStatuses(t.Context(), h.host()))

			w.drainWakes()
			w.follow()

			assert.Empty(t, w.continuations(author.ID), "no Task created for ready-to-merge")
			if status == "canceled" {
				assert.Equal(t, TaskCanceled, w.task(author.ID).Status, "canceled author is not re-run")
			} else {
				assert.Equal(t, TaskFailed, w.task(author.ID).Status, "failed author is not re-run")
			}

			wakes := undeliveredWakes(t, w.world, w.chat)
			require.Len(t, wakes, 1, "one ready-to-merge wake")
			assert.Contains(t, wakes[0], "ready to merge")
			assert.Contains(t, wakes[0], "merge it yourself if the spec says the coordinator merges it")
			assert.Contains(t, wakes[0], "continues")
			assert.Contains(t, wakes[0], "owner")
			assert.Contains(t, wakes[0], review.ID)
			assert.Contains(t, wakes[0], startedPR)

			// A second read and a restart never repeat the wake.
			w.drainWakes()
			w.follow()
			w.followWith(w.restarted())
			assert.Empty(t, undeliveredWakes(t, w.world, w.chat), "ready-to-merge wake is once per head")
		})
	}

	t.Run("canceled author with no verdict gets nothing", func(t *testing.T) {
		t.Parallel()

		w := newReviewWorld(t)
		w.enableCrossVendorReviewer()
		author := w.author("narrow", "Add the push retry guard.")
		w.pr = green(firstHead, "")
		w.pr.Branch = TaskPushBranch(author.ID, "")
		w.pr.Pending = []string{"Required"}
		w.follow()

		_, err := w.s.FollowUpTask(t.Context(), author.ID, AddressCoordinator, "Wait.")
		require.NoError(t, err)
		require.NoError(t, w.s.CancelTask(t.Context(), author.ID, AddressCoordinator))

		w.drainWakes()
		w.pr = red(firstHead)
		w.pr.Conflict = true
		w.follow()

		assert.Empty(t, w.continuations(author.ID), "unreviewed canceled author is not re-run")
		assert.Empty(t, undeliveredWakes(t, w.world, w.chat))
	})
}

// Scenario (issue #2837, PR #2849 review): when the author Task ended canceled or failed after a correct verdict,
// the ready_to_merge wake must wait until hypomnema/review = success is posted (and keep waiting while posting
// fails), so the coordinator is never told to merge before the status posts. When review_status is off for the
// repository, ready_to_merge wakes immediately.
func TestEndedAuthorReadyToMergeWaitsForReviewStatusPost(t *testing.T) {
	t.Parallel()

	t.Run("holds ready_to_merge until review status posts", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		w := newReviewWorld(t)
		reviewNode := w.enableCrossVendorReviewer()
		author := w.author("narrow", "Add the push retry guard.\n\nDo not merge and do not turn on auto-merge.")
		w.pr = green(firstHead, "")
		w.pr.Branch = TaskPushBranch(author.ID, "")
		w.follow()

		reviews := w.reviews()
		require.Len(t, reviews, 1)
		review := reviews[0]
		w.advance(time.Minute)
		w.finishCrossVendorReview(reviewNode, review.ID, "Verdict: correct\nHead: "+firstHead+"\nEvidence: test-verified")

		_, err := w.s.FollowUpTask(ctx, author.ID, AddressCoordinator, "Check one more thing.")
		require.NoError(t, err)
		require.NoError(t, w.s.CancelTask(ctx, author.ID, AddressCoordinator))

		w.drainWakes()
		w.follow()
		assert.Empty(t, undeliveredWakes(t, w.world, w.chat),
			"ready_to_merge must not wake before hypomnema/review is posted")

		// A failing status post wakes with the error, not ready_to_merge, and leaves ready_to_merge waiting.
		h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: firstHead}}
		failing := h.host()
		failing.Post = func(context.Context, ReviewStatus) error {
			return errors.New("github 503 service unavailable")
		}
		require.Error(t, w.s.PostReviewStatuses(ctx, failing))
		errWakes := undeliveredWakes(t, w.world, w.chat)
		require.Len(t, errWakes, 1)
		assert.Contains(t, errWakes[0], "github 503 service unavailable")
		assert.NotContains(t, errWakes[0], "ready to merge")

		w.drainWakes()
		w.follow()
		assert.Empty(t, undeliveredWakes(t, w.world, w.chat),
			"ready_to_merge must keep waiting while review status post has not succeeded")

		// Once PostReviewStatuses succeeds, the next follower pass emits ready_to_merge.
		require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
		require.Len(t, h.posted, 1)
		assert.Equal(t, githost.StatusSuccess, h.posted[0].State)
		assert.Equal(t, firstHead, h.posted[0].Head)

		w.follow()
		wakes := undeliveredWakes(t, w.world, w.chat)
		require.Len(t, wakes, 1, "one ready-to-merge wake after status posts")
		assert.Contains(t, wakes[0], "ready to merge")
		assert.Contains(t, wakes[0], review.ID)
		assert.Contains(t, wakes[0], startedPR)
	})

	t.Run("wakes immediately when review_status is disabled", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		w := newReviewWorld(t)
		_, err := w.s.AddRepo(ctx, "hypomnema", "kl3inIT/hypomnema", "", "", "", "", new(false), nil, nil)
		require.NoError(t, err)
		reviewNode := w.enableCrossVendorReviewer()
		author := w.author("narrow", "Add the push retry guard.\n\nDo not merge and do not turn on auto-merge.")
		w.pr = green(firstHead, "")
		w.pr.Branch = TaskPushBranch(author.ID, "")
		w.follow()

		reviews := w.reviews()
		require.Len(t, reviews, 1)
		review := reviews[0]
		w.advance(time.Minute)
		w.finishCrossVendorReview(reviewNode, review.ID, "Verdict: correct\nHead: "+firstHead+"\nEvidence: test-verified")

		_, err = w.s.FollowUpTask(ctx, author.ID, AddressCoordinator, "Check one more thing.")
		require.NoError(t, err)
		require.NoError(t, w.s.CancelTask(ctx, author.ID, AddressCoordinator))

		w.drainWakes()
		w.follow()
		wakes := undeliveredWakes(t, w.world, w.chat)
		require.Len(t, wakes, 1, "disabled review_status emits ready_to_merge immediately")
		assert.Contains(t, wakes[0], "ready to merge")
		assert.Contains(t, wakes[0], review.ID)
	})
}

// Scenario (issue #2804, vmap-cdp !204 later conflicting with main): after a correct verdict and a canceled author,
// the pull request later conflicts with its base. The control plane creates one ci_fix Task continuing the canceled
// author (without re-running the canceled author itself), and never doubles it on a second read or restart.
func TestConflictingHeadAfterCorrectVerdictWithCanceledAuthorGetsCIFixTask(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	reviewNode := w.enableCrossVendorReviewer()
	author := w.author("narrow", "Add the push retry guard.")
	w.pr = green(firstHead, "")
	w.pr.Branch = TaskPushBranch(author.ID, "")
	w.follow()

	reviews := w.reviews()
	require.Len(t, reviews, 1)
	w.advance(time.Minute)
	w.finishCrossVendorReview(reviewNode, reviews[0].ID, "Verdict: correct\nHead: "+firstHead+"\nEvidence: test-verified")

	_, err := w.s.FollowUpTask(t.Context(), author.ID, AddressCoordinator, "Wait.")
	require.NoError(t, err)
	require.NoError(t, w.s.CancelTask(t.Context(), author.ID, AddressCoordinator))

	// Post the queued correct review status, then first pass while green wakes the coordinator once that it is ready
	// to merge (issue #2837).
	h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: firstHead}}
	require.NoError(t, w.s.PostReviewStatuses(t.Context(), h.host()))
	w.drainWakes()
	w.follow()
	require.Len(t, undeliveredWakes(t, w.world, w.chat), 1)
	assert.Empty(t, w.continuations(author.ID))

	// Later, after another MR merges into main, !204 conflicts at the same head.
	w.drainWakes()
	w.pr = green(firstHead, "")
	w.pr.Branch = TaskPushBranch(author.ID, "")
	w.pr.Conflict = true
	w.follow()

	fixes := w.continuations(author.ID)
	require.Len(t, fixes, 1, "one ci_fix Task continuing the canceled author")
	fix := fixes[0]
	assert.Equal(t, "implementer", fix.Profile)
	assert.Equal(t, "narrow", fix.Kind)
	assert.Equal(t, TaskReady, fix.Status)
	assert.Contains(t, fix.Spec, "Pull request: "+startedPR+"\nHead: "+firstHead)
	assert.Contains(t, fix.Spec, "conflicts with its base at "+firstHead[:12])
	assert.Contains(t, fix.Spec, "Add the push retry guard.")
	assert.Equal(t, TaskCanceled, w.task(author.ID).Status, "canceled author itself stays canceled")

	wakes := undeliveredWakes(t, w.world, w.chat)
	require.Len(t, wakes, 1)
	assert.Contains(t, wakes[0], "created Task "+fix.ID+", continuing task "+author.ID)

	// A second read and a restart never double the ci_fix Task.
	w.follow()
	w.followWith(w.restarted())
	assert.Len(t, w.continuations(author.ID), 1, "one ci_fix Task per head")
}

// Regression (PR #2805 finding 1): when an earlier read in the same pass cached a green head H, and a webhook
// observes a newer head H2 before settleEndedTaskPullRequests runs, the cached snapshot keeps its original read
// timestamp so staleRead rejects it instead of emitting a ready_to_merge wake for H.
func TestEndedAuthorIgnoresCachedStaleHead(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	reviewNode := w.enableCrossVendorReviewer()
	author := w.author("narrow", "Add the push retry guard.")
	w.pr = green(firstHead, "")
	w.pr.Branch = TaskPushBranch(author.ID, "")
	w.follow()

	reviews := w.reviews()
	require.Len(t, reviews, 1)
	w.advance(time.Minute)
	w.finishCrossVendorReview(reviewNode, reviews[0].ID, "Verdict: correct\nHead: "+firstHead+"\nEvidence: test-verified")

	_, err := w.s.FollowUpTask(t.Context(), author.ID, AddressCoordinator, "Wait.")
	require.NoError(t, err)
	require.NoError(t, w.s.CancelTask(t.Context(), author.ID, AddressCoordinator))

	// A second open Run has a succeeded Task watching the same PR so FollowPullRequests reads and caches it first.
	otherRun, err := w.s.CreateRun(t.Context(), NewRun{
		Objective: "Watch PR", CreatedBy: "pi", ChatID: w.chat, Repo: w.run.Repo,
	})
	require.NoError(t, err)
	otherTasks, err := w.s.CreateTasks(t.Context(), otherRun.ID, []NewTask{{
		Ref: "watch", Profile: "explorer", Kind: "quick", Spec: "Watch PR.",
	}})
	require.NoError(t, err)
	_, oc := w.start(otherTasks[0].ID)
	require.NoError(t, w.finish(oc, withPR(success("Observed PR."), startedPR)))

	w.drainWakes()

	// During the first (host) read in the pass, a webhook observes secondHead at T2 > T1, then the clock moves to T3
	// before settleEndedTaskPullRequests consumes the cached snapshot of firstHead.
	calls := 0
	err = w.s.FollowPullRequests(t.Context(), func(ctx context.Context, f FollowedRequest,
	) (githost.Request, githost.RequestState, error) {
		calls++
		st := green(firstHead, "")
		st.Branch = TaskPushBranch(author.ID, "")

		if calls == 1 {
			w.advance(10 * time.Second)
			observedAt := w.clock.Now().UnixMilli()
			require.NoError(t, w.s.write(ctx, func(q *store.Queries, _ int64) error {
				return q.ObserveReviewHead(ctx, store.ObserveReviewHeadParams{
					PullRequest: startedPR, Head: secondHead, ObservedAt: observedAt,
				})
			}))
			w.advance(10 * time.Second)
		}

		return githost.Request{Repo: f.Repo, Number: 1760}, st, nil
	}, true)
	require.NoError(t, err)
	assert.Equal(t, 1, calls, "the pass cached the first read")
	assert.Empty(t, undeliveredWakes(t, w.world, w.chat), "stale cached head H must not emit a ready_to_merge wake")
}

// Regression (PR #2805 finding 2): if the base branch moved and caused a conflict while the fix-round Task updated
// the pull request's Verification section without pushing, the unchanged head still gets its one same-head re-review.
func TestFixRoundWithoutPushRereviewsOnConflictingUnchangedHead(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	w.branchHello(w.node.ID, true)
	author := w.author("narrow", "Add the push retry guard.")
	firstReview := w.verdict(firstHead, evidenceMissingFinding)

	w.pr = green(firstHead, "")
	w.pr.Branch = TaskPushBranch(author.ID, "")
	w.follow()

	fixes := w.continuations(author.ID)
	require.Len(t, fixes, 1)

	w.advance(time.Minute)
	_, c := w.start(fixes[0].ID)
	require.NoError(t, w.s.RecordPublishedPRBody(t.Context(), w.again(c), PublishedPRBody{
		PullRequest: startedPR,
		SHA256:      githost.BodySHA256("Updated Verification section; no push."),
		UpdatedAt:   "2026-11-07T09:01:00Z",
	}))
	require.NoError(t, w.finish(c, withPR(success("Updated Verification section; no push."), startedPR)))

	// Base moved while fixing Verification, so the unchanged head now conflicts.
	w.drainWakes()
	w.pr = green(firstHead, "")
	w.pr.Branch = TaskPushBranch(author.ID, "")
	w.pr.Conflict = true
	w.follow()

	require.Len(t, w.followUps(firstReview.ID), 1, "same-head re-review is sent even when the unchanged head conflicts")
}

// Regression (PR #2805 finding 3): upgrading to the review_rounds migration backfills review_rounds.fix_task_id from the
// existing fix_round escalation event so an in-flight fix round created before the upgrade still triggers a re-review.
func TestUpgradeBackfillsFixTaskIDForExistingFixRound(t *testing.T) {
	t.Parallel()

	own := migrationVersion(t, "_review_rounds_rereview_ready.sql")
	db, p := databaseAt(t, own-1)
	ctx := t.Context()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC).UnixMilli()

	_, err := db.ExecContext(ctx,
		`INSERT INTO runs (id, objective, status, created_by, repo, created_at, updated_at) VALUES ('run_1', 'Fix PR', 'open', 'owner', 'acme/widgets', ?, ?)`,
		now, now)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx,
		`INSERT INTO tasks (id, run_id, position, profile, kind, status, spec, created_at, updated_at)
		 VALUES ('tsk_author', 'run_1', 0, 'implementer', 'narrow', 'succeeded', 'spec', ?, ?),
		        ('tsk_fix', 'run_1', 1, 'implementer', 'narrow', 'ready', 'fix spec', ?, ?)`,
		now, now, now, now)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx,
		`INSERT INTO review_rounds (pull_request, head, action, task_id, at) VALUES (?, ?, 'fix_round', 'tsk_author', ?)`,
		startedPR, firstHead, now)
	require.NoError(t, err)

	payload, err := json.Marshal(map[string]any{
		"kind":         "review_round",
		"state":        "fix_round",
		"pull_request": startedPR,
		"head":         firstHead,
		"fix_task":     "tsk_fix",
	})
	require.NoError(t, err)
	_, err = db.ExecContext(ctx,
		`INSERT INTO events (kind, run_id, task_id, payload, created_at) VALUES ('escalation', 'run_1', 'tsk_author', ?, ?)`,
		string(payload), now)
	require.NoError(t, err)

	_, err = p.UpTo(ctx, own)
	require.NoError(t, err)

	fixTaskID, err := store.New(db).FixRoundTaskOf(ctx, store.FixRoundTaskOfParams{
		PullRequest: startedPR, Head: firstHead,
	})
	require.NoError(t, err)
	assert.Equal(t, "tsk_fix", fixTaskID, "migration backfills fix_task_id from the fix_round escalation event")
}

// Regression (PR #2805 finding 4): after a correct verdict and a canceled author, a conflicting head still gets a
// ci_fix Task even if auto-merge is armed (the canceled author cannot receive a settling follow-up).
func TestConflictingHeadAfterCorrectVerdictWithCanceledAuthorAndArmedAutoMergeGetsCIFixTask(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	reviewNode := w.enableCrossVendorReviewer()
	author := w.author("narrow", "Add the push retry guard.")
	w.pr = green(firstHead, "")
	w.pr.Branch = TaskPushBranch(author.ID, "")
	w.follow()

	reviews := w.reviews()
	require.Len(t, reviews, 1)
	w.advance(time.Minute)
	w.finishCrossVendorReview(reviewNode, reviews[0].ID, "Verdict: correct\nHead: "+firstHead+"\nEvidence: test-verified")

	_, err := w.s.FollowUpTask(t.Context(), author.ID, AddressCoordinator, "Wait.")
	require.NoError(t, err)
	require.NoError(t, w.s.CancelTask(t.Context(), author.ID, AddressCoordinator))

	w.drainWakes()
	w.pr = green(firstHead, "")
	w.pr.Branch = TaskPushBranch(author.ID, "")
	w.pr.AutoMerge = true
	w.pr.Conflict = true
	w.follow()

	fixes := w.continuations(author.ID)
	require.Len(t, fixes, 1, "one ci_fix Task continuing the canceled author even with auto-merge armed")
	assert.Contains(t, fixes[0].Spec, "conflicts with its base at "+firstHead[:12])
	assert.Equal(t, TaskCanceled, w.task(author.ID).Status, "canceled author itself stays canceled")
}

// Regression (PR #2805 P2 follow-up): same-head re-review notes for GitLab MRs name `glab mr view` rather than
// `gh pr view`.
func TestRereviewNoteUsesGitLabCLIForGitLabMR(t *testing.T) {
	t.Parallel()

	fix := store.Task{ID: "tsk_fix"}
	f := FollowedRequest{
		Kind:    githost.GitLab,
		URL:     "https://gitlab.example.com/group/proj/-/merge_requests/207",
		Request: githost.Request{Repo: githost.Repo{Host: "gitlab.example.com", Path: "group/proj"}, Number: 207},
	}

	note := rereviewNote(fix, f, firstHead)
	assert.Contains(t, note, "`glab mr view 207 -R group/proj`")
	assert.NotContains(t, note, "gh pr view")
}
