package orchestration

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// Scenario (issue #2833): a fix round ends with no new commit and the pull request body on GitHub is unchanged
// (no publish_pr_body record and no body hash change, or matching hash). The control plane must NOT re-review
// the unchanged body: it sends the fix Task's worker back with a follow-up saying "the body on GitHub is unchanged",
// wakes the coordinator with one line saying so, and does NOT count that send-back as a review round.
func TestFixRoundWithoutPushUnchangedBodySendsWorkerBack(t *testing.T) {
	t.Parallel()

	const answer = "Updated the Verification section; no push needed."

	t.Run("no publish_pr_body and no body hash sends worker back", func(t *testing.T) {
		t.Parallel()

		w := newReviewWorld(t)
		w.branchHello(w.node.ID, true)
		author := w.author("narrow", "Add the push retry guard.")
		firstReview := w.verdict(firstHead, evidenceMissingFinding)

		w.pr = green(firstHead, "")
		w.pr.Branch = TaskPushBranch(author.ID, "")
		w.follow()

		fixes := w.continuations(author.ID)
		require.Len(t, fixes, 1, "one fix round")
		fix := fixes[0]

		w.advance(time.Minute)
		_, c := w.start(fix.ID)
		require.NoError(t, w.finish(c, withPR(success(answer), startedPR)))

		w.drainWakes()
		w.follow()

		assert.Empty(t, w.followUps(firstReview.ID), "no re-review follow-up when the PR body is unchanged")

		fixFollowUps := w.followUps(fix.ID)
		require.Len(t, fixFollowUps, 1, "the fix Task worker is sent back")
		assert.Contains(t, fixFollowUps[0].Note, "the body on GitHub is unchanged")

		wakes := undeliveredWakes(t, w.world, w.chat)
		require.Len(t, wakes, 1)
		assert.Contains(t, wakes[0], "body on GitHub is unchanged")

		rereviews, err := w.s.read().RereviewRoundsOf(t.Context(), startedPR)
		require.NoError(t, err)
		assert.Empty(t, rereviews, "send-back is not recorded as a rereview round")
	})

	t.Run("matching body hash sends worker back, then real update triggers rereview", func(t *testing.T) {
		t.Parallel()

		oldHash := githost.BodySHA256("## Verification\nOld evidence")
		newHash := githost.BodySHA256("## Verification\nNew evidence at head")
		const oldUpdatedAt = "2026-12-17T07:18:41Z"
		const newUpdatedAt = "2026-12-18T08:00:00Z"

		w := newReviewWorld(t)
		w.branchHello(w.node.ID, true)
		author := w.author("narrow", "Add the push retry guard.")
		firstReview := w.verdict(firstHead, evidenceMissingFinding)

		w.pr = green(firstHead, "")
		w.pr.Branch = TaskPushBranch(author.ID, "")
		w.pr.BodySHA256 = oldHash
		w.pr.UpdatedAt = oldUpdatedAt
		w.follow()

		fixes := w.continuations(author.ID)
		require.Len(t, fixes, 1)
		fix := fixes[0]

		// First attempt: worker claims done without changing the body.
		w.advance(time.Minute)
		_, c1 := w.start(fix.ID)
		require.NoError(t, w.finish(c1, withPR(success(answer), startedPR)))

		w.drainWakes()
		w.follow()

		assert.Empty(t, w.followUps(firstReview.ID), "no re-review when body hash matches review's hash")

		fixFollowUps := w.followUps(fix.ID)
		require.Len(t, fixFollowUps, 1, "worker sent back")
		assert.Contains(t, fixFollowUps[0].Note, "the body on GitHub is unchanged")
		assert.Contains(t, fixFollowUps[0].Note, oldHash)
		assert.Contains(t, fixFollowUps[0].Note, oldUpdatedAt)

		// Round count is unchanged: still 1 completed round (the initial failed review).
		rereviews, err := w.s.read().RereviewRoundsOf(t.Context(), startedPR)
		require.NoError(t, err)
		assert.Empty(t, rereviews)

		// Second attempt (after send-back): worker calls publish_pr_body with a new body hash and finishes.
		w.advance(time.Minute)
		_, c2 := w.start(fix.ID)
		require.NoError(t, w.s.RecordPublishedPRBody(t.Context(), w.again(c2), PublishedPRBody{
			PullRequest: startedPR,
			SHA256:      newHash,
			UpdatedAt:   newUpdatedAt,
		}))
		require.NoError(t, w.finish(c2, withPR(success("Updated Verification via publish_pr_body."), startedPR)))

		w.drainWakes()
		w.pr.BodySHA256 = newHash
		w.pr.UpdatedAt = newUpdatedAt
		w.follow()

		require.Len(t, w.followUps(firstReview.ID), 1, "changed body hash triggers re-review")
		rereviews, err = w.s.read().RereviewRoundsOf(t.Context(), startedPR)
		require.NoError(t, err)
		assert.Len(t, rereviews, 1)
	})

	t.Run("changed body hash read via App without publish_pr_body triggers rereview", func(t *testing.T) {
		t.Parallel()

		oldHash := githost.BodySHA256("old body")
		newHash := githost.BodySHA256("updated body")

		w := newReviewWorld(t)
		w.branchHello(w.node.ID, true)
		author := w.author("narrow", "Add the push retry guard.")
		firstReview := w.verdict(firstHead, evidenceMissingFinding)

		w.pr = green(firstHead, "")
		w.pr.Branch = TaskPushBranch(author.ID, "")
		w.pr.BodySHA256 = oldHash
		w.follow()

		fixes := w.continuations(author.ID)
		require.Len(t, fixes, 1)
		fix := fixes[0]

		w.advance(time.Minute)
		_, c := w.start(fix.ID)
		require.NoError(t, w.finish(c, withPR(success(answer), startedPR)))

		w.pr.BodySHA256 = newHash
		w.follow()

		require.Len(t, w.followUps(firstReview.ID), 1, "fallback App read with different body hash triggers re-review")
		assert.Empty(t, w.followUps(fix.ID))
	})
}
