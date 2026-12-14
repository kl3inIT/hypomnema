package orchestration

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// routeImplementers is the owner applying a role routing whose implementer chain for narrow Tasks is the entries, in
// order; the other roles keep the default's.
func (w *world) routeImplementers(entries ...string) {
	w.t.Helper()
	const head, tail = "  narrow:\n", "  quick: &flash_trial\n"
	source := profilestore.DefaultRoleRouting
	start, end := strings.Index(source, head), strings.Index(source, tail)
	require.True(w.t, start >= 0 && end > start, "the default implementer chain moved")
	require.NoError(w.t, w.s.Profiles().ApplyRoleRouting(w.t.Context(),
		source[:start+len(head)]+strings.Join(entries, "")+source[end:]))
}

// workedDownItsChain runs a Task down the entries, each of which answers and then meets its limit: DeepSeek and Hy4 rest
// for an hour, Codex for fifteen. The Task ends with every entry answered and the routing as the owner has it now:
// [Codex, Claude, DeepSeek, Hy4], two hours later, Codex still resting.
func workedDownItsChain(t *testing.T, w *world, task Task) {
	t.Helper()
	type step struct {
		model, route string
		until        time.Duration
	}
	for _, s := range []step{
		{deepseekModel, ompRoute, time.Hour},
		{hy4Model, ompRoute, time.Hour},
		{"codex-subscription/gpt-6.2-sol", "/v1/responses", 15 * time.Hour},
	} {
		created := w.schedule().Created
		require.Len(t, created, 1, "the Task runs on %s", s.model)
		d := w.dispatchOf(created[0])
		require.Equal(t, s.model, d.Model)
		call := w.begin(d.ID)
		w.answered(d.ID, "ok", 100)
		w.gatewayCooling(s.route, s.model, t0.Add(s.until))
		w.answered(d.ID, "no_account", 0)
		require.NoError(t, w.finish(call, Outcome{Class: FailureRateLimited}))
	}
	w.advance(2 * time.Hour)
	w.alive(w.node)
}

// Scenario (issues #2751, #2749): a review whose models all answered it and met their limits, then the first to rest ends
// while the others still rest. A review on a model that answered it is better than a review that waits: it goes to the
// first free model of its chain.
func TestAReviewGoesBackToAModelThatAnsweredItWhenNoOtherIsFree(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	w.routeReviews(deepseekEntry, hy4Entry, codexEntry, claudeEntry)
	author := claudeAuthor(t, w)
	review := w.tasks(NewTask{Ref: "review", Profile: "reviewer", ReviewOf: author.ID, Spec: "review"})[0]
	workedDownItsChain(t, w, review)
	w.routeReviews(codexEntry, claudeEntry, deepseekEntry, hy4Entry)

	created := w.schedule().Created
	require.Len(t, created, 1, "waits: %s", w.task(review.ID).WaitingReason)
	again := w.dispatchOf(created[0])
	assert.Equal(t, review.ID, again.TaskID)
	assert.Equal(t, deepseekModel, again.Model, "the first free entry in chain order, though it answered")
	assert.Empty(t, w.task(review.ID).WaitingReason)
}

// Scenario (issue #2749): the same state for an implementer goes back to the first model that recovered, as a review
// does: no role skips a model for having answered.
func TestAnImplementerGoesBackToAModelThatAnsweredIt(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	w.routeImplementers(deepseekEntry, hy4Entry, codexEntry)
	task := w.tasks(NewTask{Ref: "work", Kind: "narrow", Spec: "work"})[0]
	workedDownItsChain(t, w, task)
	w.routeImplementers(codexEntry, deepseekEntry, hy4Entry)

	created := w.schedule().Created
	require.Len(t, created, 1, "waits: %s", w.task(task.ID).WaitingReason)
	assert.Equal(t, deepseekModel, w.dispatchOf(created[0]).Model, "the first free entry in chain order")
}

// Scenario (issue #2751): the author's vendor stays out of the chain, though every other entry rests.
func TestAReviewNeverGoesBackToTheAuthorsVendor(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	w.routeReviews(deepseekEntry, hy4Entry, codexEntry, claudeEntry)
	author := claudeAuthor(t, w)
	review := w.tasks(NewTask{Ref: "review", Profile: "reviewer", ReviewOf: author.ID, Spec: "review"})[0]
	workedDownItsChain(t, w, review)
	w.restUntil(ompRoute, deepseekModel, t0.Add(20*time.Hour))
	w.restUntil(ompRoute, hy4Model, t0.Add(20*time.Hour))
	w.routeReviews(codexEntry, claudeEntry, deepseekEntry, hy4Entry)

	require.Empty(t, w.schedule().Created)
	assert.Contains(t, w.task(review.ID).WaitingReason,
		"claude-subscription/claude-opus-5-5: skipped, the same vendor as the author (anthropic)")
}

// Scenario (issue #2751): a vendor that refused the Task is not asked again, though it answered the Task before it
// refused and its model is free.
func TestAReviewNeverGoesBackToAVendorThatRefusedIt(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	w.routeReviews(codexEntry, deepseekEntry, hy4Entry)
	author := claudeAuthor(t, w)
	review := w.tasks(NewTask{Ref: "review", Profile: "reviewer", ReviewOf: author.ID, Spec: "review"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	refused := w.dispatchOf(created[0])
	call := w.begin(refused.ID)
	w.answered(refused.ID, "ok", 100)
	require.NoError(t, w.finish(call, Outcome{Class: FailurePolicyRefusal, Result: Result{Summary: "refused"}}))
	for _, model := range []string{deepseekModel, hy4Model} {
		created = w.schedule().Created
		require.Len(t, created, 1)
		d := w.dispatchOf(created[0])
		require.Equal(t, model, d.Model)
		call = w.begin(d.ID)
		w.answered(d.ID, "ok", 100)
		w.gatewayCooling(ompRoute, model, t0.Add(time.Hour))
		w.answered(d.ID, "no_account", 0)
		require.NoError(t, w.finish(call, Outcome{Class: FailureRateLimited}))
	}
	w.advance(2 * time.Hour)
	w.alive(w.node)
	w.restUntil(ompRoute, hy4Model, t0.Add(20*time.Hour))
	w.routeReviews(hy4Entry, codexEntry, deepseekEntry)

	created = w.schedule().Created
	require.Len(t, created, 1, "waits: %s", w.task(review.ID).WaitingReason)
	assert.Equal(t, deepseekModel, w.dispatchOf(created[0]).Model, "Codex, first in chain order, refused the Task")
}

// restUntil moves the end of a model's rest at the gateway.
func (w *world) restUntil(route, model string, reset time.Time) {
	w.t.Helper()
	_, err := w.db.ExecContext(w.t.Context(),
		"UPDATE gateway_model_cooling SET resets_at = ? WHERE route = ? AND model = ?", reset.UnixMilli(), route, model)
	require.NoError(w.t, err)
}
