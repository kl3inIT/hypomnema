package orchestration

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario (issue #2766): rate limits count toward no breaker, so a Task could try again and again; its Dispatches
// that end failed in a row are bounded by MaxTaskAttempts, at which it fails, and a reopened Task counts again.
func TestATaskFailsAtItsMaxAttemptsInARow(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	a := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0].ID

	for range MaxTaskAttempts - 1 {
		w.failOnce(a, FailureRateLimited)
		w.advance(UsageLimitCooldown)
	}
	assert.Equal(t, TaskReady, w.task(a).Status)
	assert.Zero(t, w.task(a).FailureCount, "a rate limit is no counted failure")

	w.failOnce(a, FailureRateLimited)
	assert.Equal(t, TaskFailed, w.task(a).Status)
	assert.Equal(t, "30 attempts in a row ended without success; the last: rate_limited", w.task(a).Result)

	require.NoError(t, w.s.ReopenTask(t.Context(), a, false))
	w.advance(UsageLimitCooldown)
	w.failOnce(a, FailureRateLimited)
	assert.Equal(t, TaskReady, w.task(a).Status, "reopening starts the count again")
}
