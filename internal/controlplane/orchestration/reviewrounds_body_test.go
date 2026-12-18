package orchestration

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario (issue #2833): a fix round ends with no new commit and the pull request body on GitHub is unchanged
// (no publish_pr_body record and no body hash change). The control plane must NOT re-review the unchanged body:
// it sends the fix Task's worker back with a follow-up saying "the body on GitHub is unchanged", wakes the
// coordinator with one line saying so, and does NOT count that send-back as a review round.
func TestFixRoundWithoutPushUnchangedBodySendsWorkerBack(t *testing.T) {
	t.Parallel()

	const answer = "Updated the Verification section; no push needed."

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

	// Send-back must not count as a review round.
	rereviews, err := w.s.read().RereviewRoundsOf(t.Context(), startedPR)
	require.NoError(t, err)
	assert.Empty(t, rereviews, "send-back is not recorded as a rereview round")
}
