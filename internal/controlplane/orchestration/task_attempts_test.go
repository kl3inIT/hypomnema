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

// Scenario (issue #2766): a Dispatch at the attempt cap that ends in a class that blocks the Task, not one that
// retries it, keeps its block: a provider's refusal stays the owner's to reopen, and a login stays waited for.
func TestABlockingFailureAtTheAttemptCapKeepsItsBlock(t *testing.T) {
	t.Parallel()

	for class, want := range map[FailureClass]string{
		FailurePolicyRefusal: "blocked:policy_refusal",
		FailureNeedsAuth:     "blocked:needs_auth",
	} {
		t.Run(string(class), func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			a := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0].ID

			for range MaxTaskAttempts - 1 {
				w.failOnce(a, FailureRateLimited)
				w.advance(UsageLimitCooldown)
			}

			_, c := w.start(a)
			require.NoError(t, w.finish(c, Outcome{Class: class, Result: Result{Summary: refusalMessage}}))
			assert.Equal(t, want, w.statuses()["a"])
		})
	}
}

// Scenario (review of PR #2767): a refusal at the attempt cap of a Task whose chain still has an unrefused vendor
// does not hand it off, which would start a Dispatch past the cap; it blocks for the owner to reopen.
func TestARefusalAtTheAttemptCapHandsNothingOff(t *testing.T) {
	t.Parallel()

	w := roleWorld(t)
	task := w.tasks(NewTask{Ref: "role", Spec: "make the change"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)

	_, err := w.db.ExecContext(t.Context(), `UPDATE tasks SET attempts = ? WHERE id = ?`, MaxTaskAttempts-1, task.ID)
	require.NoError(t, err)

	first := w.dispatchOf(created[0])
	require.NoError(t, w.finish(w.begin(first.ID),
		Outcome{Class: FailurePolicyRefusal, Result: Result{Summary: refusalMessage}}))
	assert.Equal(t, "blocked:policy_refusal", w.statuses()["make the change"])
	assert.Empty(t, w.schedule().Created)
}
