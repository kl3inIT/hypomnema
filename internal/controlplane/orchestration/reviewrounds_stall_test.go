package orchestration

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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

// Scenario (issue #2804, vmap-cdp !207 / !206): a review finds the pull request incorrect for missing evidence; the
// fix-round Task runs what was missing, updates the pull request's Verification section without pushing a new commit,
// and succeeds. The control plane starts one same-head re-review itself, saying the head is unchanged and answered in
// the description/Verification, and never doubles it on a second read or after a restart. The re-review counts toward
// the review round limit as a round does today.
func TestFixRoundWithoutPushGetsOneSameHeadRereview(t *testing.T) {
	t.Parallel()

	t.Run("rereview passes and moves to auto-merge", func(t *testing.T) {
		t.Parallel()

		w := newReviewWorld(t)
		reviewNode := w.enableCrossVendorReviewer()
		author := w.author("narrow", "Add the push retry guard.")
		firstReview := w.verdict(firstHead, evidenceMissingFinding)

		w.pr = green(firstHead, "")
		w.pr.Branch = TaskPushBranch(author.ID, "")
		w.follow()

		fixes := w.continuations(author.ID)
		require.Len(t, fixes, 1, "one fix round")
		fix := fixes[0]

		// The fix round updates Verification without pushing a new commit.
		w.advance(time.Minute)
		_, c := w.start(fix.ID)
		require.NoError(t, w.finish(c, withPR(
			success("Ran e2e and wrote the result into the pull request's Verification section; no push needed."),
			startedPR,
		)))

		w.drainWakes()
		w.follow()

		reviews := w.reviews()
		require.Len(t, reviews, 2, "one same-head re-review added")
		rereview := reviews[1]
		assert.Equal(t, "reviewer", rereview.Profile)
		assert.Equal(t, "narrow", rereview.Kind)
		assert.Equal(t, "medium", rereview.Effort)
		assert.Equal(t, TaskReady, rereview.Status)
		assert.Contains(t, rereview.Spec, "Review pull request: "+startedPR+"\nHead: "+firstHead)
		assert.Contains(t, rereview.Spec, "head is unchanged")
		assert.Contains(t, rereview.Spec, "description/Verification")
		assert.Contains(t, rereview.Spec, "## Earlier review (Task "+firstReview.ID+")\n\n"+evidenceMissingFinding)
		assert.Contains(t, rereview.Spec, "## The author's answer (Task "+fix.ID+")")
		assert.Contains(t, rereview.Spec, "Add the push retry guard.")

		wakes := undeliveredWakes(t, w.world, w.chat)
		require.Len(t, wakes, 1)
		assert.Contains(t, wakes[0], rereview.ID)

		// A second read and a restart never double the re-review.
		w.follow()
		w.followWith(w.restarted())
		assert.Len(t, w.reviews(), 2, "no duplicate same-head re-review")

		// Once the re-review comes back correct at the same head, the follow-up proceeds on the fix round Task.
		w.advance(time.Minute)
		w.finishCrossVendorReview(reviewNode, rereview.ID, "Verdict: correct\nHead: "+firstHead+"\nEvidence: test-verified")
		w.follow()
		assert.Len(t, w.followUps(fix.ID), 1, "correct re-review moves on to auto-merge follow-up")
	})

	t.Run("rereview counts toward the review round limit", func(t *testing.T) {
		t.Parallel()

		w := newReviewWorld(t)
		reviewNode := w.enableCrossVendorReviewer()
		author := w.author("narrow", "Add the push retry guard.")

		// Round 1 on secondHead ended incorrect; author pushed firstHead and round 2 ended incorrect.
		w.verdict(secondHead, "Verdict: incorrect\nHead: "+secondHead+"\n[P1] missing guard.")
		w.advance(time.Minute)
		w.verdict(firstHead, evidenceMissingFinding)

		w.pr = green(firstHead, "")
		w.pr.Branch = TaskPushBranch(author.ID, "")
		w.follow()

		fixes := w.continuations(author.ID)
		require.Len(t, fixes, 1)
		fix := fixes[0]

		w.advance(time.Minute)
		_, c := w.start(fix.ID)
		require.NoError(t, w.finish(c, withPR(success("Updated Verification; no push."), startedPR)))

		w.follow()
		reviews := w.reviews()
		require.Len(t, reviews, 3, "round 3 is the same-head re-review")

		w.advance(time.Minute)
		w.finishCrossVendorReview(reviewNode, reviews[2].ID, evidenceMissingFinding)

		// Three rounds ended incorrect (round 1 on secondHead, round 2 on firstHead, round 3 re-review on firstHead):
		// the owner's Inbox holds the review limit item and no further automatic review or fix is started.
		items, err := w.s.read().OpenReviewStallTodosOfRun(t.Context(), w.run.ID)
		require.NoError(t, err)
		assert.Len(t, items, 1, "re-review counted as round 3 toward the review round limit")

		w.follow()
		assert.Len(t, w.reviews(), 3, "no automatic review past the limit")
		assert.Len(t, w.continuations(author.ID), 1, "no automatic fix past the limit")
	})
}

// Scenario (issue #2804): a fix round that did push a new head keeps today's behaviour: one review of the new head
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

	// First pass while green wakes the coordinator once that it is ready to merge.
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
