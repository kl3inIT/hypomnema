package orchestration

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// readBeforeReview is a follower's pass over author's pull request while its CI runs: it sees the body sha256 the
// reviewer started next then reads (issue #2848).
func (w *reviewWorld) readBeforeReview(author Task, body string) {
	w.t.Helper()

	w.pr = green(firstHead, "")
	w.pr.Pending = []string{"Required"}
	w.pr.Branch = TaskPushBranch(author.ID, "")
	w.pr.BodySHA256 = body
	w.follow()
}

// Scenario (issue #2833): a fix round ends with no new commit and the pull request body on GitHub is unchanged
// (no publish_pr_body record and no body hash change, or matching hash). The control plane must NOT re-review
// the unchanged body: it sends the fix Task's worker back with a follow-up saying "the body on GitHub is unchanged",
// wakes the coordinator with one line saying so, and does NOT count that send-back as a review round.
func TestFixRoundWithoutPushUnchangedBodySendsWorkerBack(t *testing.T) {
	t.Parallel()

	const answer = "Updated the Verification section; no push needed."

	t.Run("empty PR body hash is unknown and triggers rereview", func(t *testing.T) {
		t.Parallel()

		oldHash := githost.BodySHA256("## Verification\nOld evidence")

		w := newReviewWorld(t)
		w.branchHello(w.node.ID, true)
		author := w.author("narrow", "Add the push retry guard.")
		w.readBeforeReview(author, oldHash)
		firstReview := w.verdict(firstHead, evidenceMissingFinding)

		w.pr = green(firstHead, "")
		w.pr.Branch = TaskPushBranch(author.ID, "")
		w.pr.BodySHA256 = oldHash
		w.follow()

		fixes := w.continuations(author.ID)
		require.Len(t, fixes, 1, "one fix round")
		fix := fixes[0]

		w.advance(time.Minute)
		_, c := w.start(fix.ID)
		require.NoError(t, w.finish(c, withPR(success(answer), startedPR)))

		// Host returns empty body hash (unknown): must re-review rather than treating as unchanged.
		w.pr.BodySHA256 = ""
		w.drainWakes()
		w.follow()

		require.Len(t, w.followUps(firstReview.ID), 1, "unknown/empty body hash triggers re-review")
		assert.Empty(t, w.followUps(fix.ID), "worker must not be sent back when body hash is empty/unknown")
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
		w.readBeforeReview(author, oldHash)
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
		w.readBeforeReview(author, oldHash)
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

// Scenario (issue #2833, review of PR #2838): a fix round that disputes a non-"evidence missing" finding without
// pushing a commit or claiming a body update must still get a same-head re-review (#2804), even though the PR body
// hash is unchanged.
func TestFixRoundWithoutPushDisputingFindingStillRereviews(t *testing.T) {
	t.Parallel()

	for name, ending := range map[string]string{
		"no word of the body":        "no code change needed.",
		"says no body was published": "no publish_pr_body call was made.",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			disputeStillRereviews(t,
				"Disputed P1: zero backoff is rejected at retry.go:19 before this branch is reached; "+ending)
		})
	}
}

func disputeStillRereviews(t *testing.T, dispute string) {
	t.Helper()

	const codeFinding = "Verdict: incorrect\nHead: " + firstHead +
		"\n[P1] internal/push/retry.go:42: retry guard allows zero backoff."

	bodyHash := githost.BodySHA256("## Verification\nAll tests pass at head")

	w := newReviewWorld(t)
	w.branchHello(w.node.ID, true)
	author := w.author("narrow", "Add the push retry guard.")
	w.readBeforeReview(author, bodyHash)
	firstReview := w.verdict(firstHead, codeFinding)

	w.pr = green(firstHead, "")
	w.pr.Branch = TaskPushBranch(author.ID, "")
	w.pr.BodySHA256 = bodyHash
	w.pr.UpdatedAt = "2026-12-18T07:00:00Z"
	w.follow()

	fixes := w.continuations(author.ID)
	require.Len(t, fixes, 1)
	fix := fixes[0]

	w.advance(time.Minute)
	_, c := w.start(fix.ID)
	require.NoError(t, w.finish(c, withPR(success(dispute), startedPR)))

	w.drainWakes()
	w.follow()

	require.Len(t, w.followUps(firstReview.ID), 1, "disputing a finding gets a same-head re-review")
	assert.Contains(t, w.followUps(firstReview.ID)[0].Note, dispute)
	assert.Empty(t, w.followUps(fix.ID), "worker disputing a finding must not be sent back for unchanged body")
}

// Scenario (issue #2833, review of PR #2838): body_unchanged send-back is bounded to at most once per fix Task. On a
// second unchanged body, the control plane must not send the worker back again or re-review; it holds the pull request
// for the owner with the existing review-stall Inbox item and wakes the coordinator.
func TestFixRoundWithoutPushSecondUnchangedBodyHoldsForOwner(t *testing.T) {
	t.Parallel()

	oldHash := githost.BodySHA256("## Verification\nOld evidence")
	const oldUpdatedAt = "2026-12-17T07:18:41Z"
	const answer = "Updated the Verification section; no push needed."

	w := newReviewWorld(t)
	w.branchHello(w.node.ID, true)
	author := w.author("narrow", "Add the push retry guard.")
	w.readBeforeReview(author, oldHash)
	firstReview := w.verdict(firstHead, evidenceMissingFinding)

	w.pr = green(firstHead, "")
	w.pr.Branch = TaskPushBranch(author.ID, "")
	w.pr.BodySHA256 = oldHash
	w.pr.UpdatedAt = oldUpdatedAt
	w.follow()

	fixes := w.continuations(author.ID)
	require.Len(t, fixes, 1)
	fix := fixes[0]

	// First unchanged body: worker is sent back once.
	w.advance(time.Minute)
	_, c1 := w.start(fix.ID)
	require.NoError(t, w.finish(c1, withPR(success(answer), startedPR)))

	w.drainWakes()
	w.follow()

	require.Len(t, w.followUps(fix.ID), 1, "first unchanged body sends worker back once")
	assert.Empty(t, w.followUps(firstReview.ID))

	// Second unchanged body on the same fix Task: must NOT loop; hold for the owner with a review-stall Inbox item.
	w.advance(time.Minute)
	_, c2 := w.start(fix.ID)
	require.NoError(t, w.finish(c2, withPR(success(answer), startedPR)))

	w.drainWakes()
	w.follow()

	assert.Len(t, w.followUps(fix.ID), 1, "no second send-back follow-up")
	assert.Empty(t, w.followUps(firstReview.ID), "no re-review on unchanged body")

	stalls, err := w.s.read().OpenReviewStallTodosOfRequest(t.Context(), startedPR)
	require.NoError(t, err)
	require.Len(t, stalls, 1, "second unchanged body opens a review-stall Inbox item for the owner")

	wakes := undeliveredWakes(t, w.world, w.chat)
	require.Len(t, wakes, 1)
	assert.Contains(t, wakes[0], "held for the owner")

	// A further follower pass does not send another follow-up or wake.
	w.drainWakes()
	w.follow()
	assert.Len(t, w.followUps(fix.ID), 1)
	assert.Empty(t, undeliveredWakes(t, w.world, w.chat))
}

// Scenario (issue #2848): the author edits the pull request's body after the reviewer read it. The baseline is the body
// the reviewer saw, not the one read when its status was delivered or its fix round created, so the fix round that
// leaves the edited body as it stands is reviewed again, not sent back as unchanged.
func TestABodyEditedAfterTheReviewerReadItIsAChange(t *testing.T) {
	t.Parallel()

	const answer = "The Verification section was updated before this round; no push needed."

	for _, delivered := range []bool{false, true} {
		t.Run(fmt.Sprintf("status delivered first %t", delivered), func(t *testing.T) {
			t.Parallel()

			seen := githost.BodySHA256("## Verification\nOld evidence")
			edited := githost.BodySHA256("## Verification\nEvidence the author added")

			w := newReviewWorld(t)
			w.branchHello(w.node.ID, true)
			author := w.author("narrow", "Add the push retry guard.")
			w.readBeforeReview(author, seen)
			review := w.verdict(firstHead, evidenceMissingFinding)

			w.pr = green(firstHead, "")
			w.pr.Branch = TaskPushBranch(author.ID, "")
			w.pr.BodySHA256 = edited

			if delivered {
				h := &statusHost{state: w.pr}
				require.NoError(t, w.s.PostReviewStatuses(t.Context(), h.host()))
				require.Len(t, h.posted, 1)
			}

			w.follow()
			fixes := w.continuations(author.ID)
			require.Len(t, fixes, 1)

			w.advance(time.Minute)
			_, c := w.start(fixes[0].ID)
			require.NoError(t, w.finish(c, withPR(success(answer), startedPR)))
			w.follow()

			assert.Len(t, w.followUps(review.ID), 1, "the reviewer has not read this body: it reviews again")
			assert.Empty(t, w.followUps(fixes[0].ID))
		})
	}
}

// Scenario (issue #2848): a fix round published a body, and the host is read after it or before it. The newer of the
// two says what the body is now: an edit that put the reviewed body back is no change, and a stale read of the host
// does not hide what was published.
func TestTheNewestOfThePublishedAndTheReadBodyCounts(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, readUpdatedAt string
		rereview            bool
	}{
		{"the reviewed body put back after it", "2026-12-18T09:00:00Z", false},
		{"a read older than it", "2026-12-18T07:00:00Z", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			reviewed := githost.BodySHA256("## Verification\nOld evidence")

			w := newReviewWorld(t)
			w.branchHello(w.node.ID, true)
			author := w.author("narrow", "Add the push retry guard.")
			w.readBeforeReview(author, reviewed)
			review := w.verdict(firstHead, evidenceMissingFinding)

			w.pr = green(firstHead, "")
			w.pr.Branch = TaskPushBranch(author.ID, "")
			w.pr.BodySHA256 = reviewed
			w.follow()
			fixes := w.continuations(author.ID)
			require.Len(t, fixes, 1)

			w.advance(time.Minute)
			_, c := w.start(fixes[0].ID)
			require.NoError(t, w.s.RecordPublishedPRBody(t.Context(), w.again(c), PublishedPRBody{
				PullRequest: startedPR, SHA256: githost.BodySHA256("new"), UpdatedAt: "2026-12-18T08:00:00Z",
			}))
			require.NoError(t, w.finish(c, withPR(success("Updated the body."), startedPR)))

			w.pr.UpdatedAt = tc.readUpdatedAt
			w.follow()

			if tc.rereview {
				assert.Len(t, w.followUps(review.ID), 1)
				assert.Empty(t, w.followUps(fixes[0].ID))
			} else {
				assert.Empty(t, w.followUps(review.ID))
				assert.Len(t, w.followUps(fixes[0].ID), 1, "sent back: the body is the reviewed one")
			}
		})
	}
}

// Scenario (issue #2848): what a fix round says it did not do is no claim that it updated the body.
func TestBodyUpdateClaimsIgnoreNegations(t *testing.T) {
	t.Parallel()

	for text, claims := range map[string]bool{
		"Updated the Verification section; no push needed.":              true,
		"Updated Verification via publish_pr_body.":                      true,
		"The PR body was updated.":                                       true,
		"I did not push, and updated the PR body.":                       true,
		"Did not change the code. Called publish_pr_body.":               true,
		"I have not updated the title, updated the description instead.": true,
		"Not only updated the PR body but reran the tests.":              true,
		"I recorded that two tests do not pass in the PR body.":          true,
		"No code change was needed - updated the PR body.":               true,
		"No code changed after I updated the PR body.":                   true,
		"P1 is wrong (no push) updated the PR body.":                     true,
		"Nothing except the PR body was updated.":                        true,
		"Recorded no regressions in the PR body.":                        true,
		"Called publish_pr_body, not `gh pr edit`.":                      true,
		"Called publish_pr_body (not `gh pr edit`).":                     true,
		"Ran publish_pr_body. Not tested on Windows.":                    true,
		"publish_pr_body did not fail.":                                  true,

		"I have not updated the PR body.":                      false,
		"I did not call publish_pr_body.":                      false,
		"I didn't call publish_pr_body: the finding is wrong.": false,
		"I didn’t call publish_pr_body.":                       false,
		"The PR body was not updated.":                         false,
		"The pull request body has never been edited.":         false,
		"publish_pr_body was not called.":                      false,
		"Disputed the finding without calling publish_pr_body": false,
		"Updated the retry test, not the description.":         false,
		"No publish_pr_body call was made; it is disputed.":    false,
		"No `publish_pr_body` was needed.":                     false,
		"There was no need to call publish_pr_body.":           false,
		"Made no call to publish_pr_body.":                     false,
		"Nothing was added to the PR body.":                    false,
		"Added nothing to the PR body.":                        false,
		"No PR body was updated.":                              false,
		"Nothing in the PR body was updated.":                  false,
		"None of the Verification section was edited.":         false,
		"The PR body no longer needs to be updated.":           false,
		"publish_pr_body did not run.":                         false,
		"`publish_pr_body` didn't run.":                        false,
		"publish_pr_body does not apply here.":                 false,
		"The publish_pr_body call was not made.":               false,
		"publish_pr_body: not called.":                         false,
		"publish_pr_body (not needed).":                        false,
		"Zero backoff is rejected at retry.go:19.":             false,
	} {
		assert.Equal(t, claims, fixRoundExpectedBodyUpdate(false, text, ""), text)
	}
}
