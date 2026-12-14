package orchestration

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
)

const (
	glmEntry = "    - {runtime: omp, provider: opencode-go, model: glm-5.3-flash}\n"
	glmModel = "opencode-go/glm-5.3-flash"
)

// runDownTheChain runs a review through the reviewer chain (codex, deepseek, hy4, glm) of a Claude author: each
// entry answers a request and then meets a limit, its rest ending at the given time, the last for good.
func runDownTheChain(t *testing.T, w *world, rests [4]time.Duration) Task {
	t.Helper()
	return runDownChainEndingAt(t, w, rests, glmEntry, glmModel)
}

// runDownChainEndingAt is runDownTheChain with another last entry.
func runDownChainEndingAt(t *testing.T, w *world, rests [4]time.Duration, lastEntry, lastModel string) Task {
	t.Helper()
	w.routeReviews(codexEntry, claudeEntry, deepseekEntry, hy4Entry, lastEntry)
	author := claudeAuthor(t, w)
	review := w.tasks(NewTask{Ref: "review", Profile: "reviewer", ReviewOf: author.ID, Spec: "review"})[0]
	models := [4]string{codexModel, deepseekModel, hy4Model, lastModel}
	for i, model := range models {
		w.alive(w.node)
		created := w.schedule().Created
		require.Len(t, created, 1, "entry %d: %s", i, w.task(review.ID).WaitingReason)
		d := w.dispatchOf(created[0])
		require.Equal(t, model, d.Model)
		call := w.begin(d.ID)
		w.answered(d.ID, "ok", 50)
		if i == 0 {
			w.codexWaits(w.clock.Now().Add(rests[i]))
		} else {
			w.gatewayCooling(ompRoute, model, w.clock.Now().Add(rests[i]))
		}
		require.NoError(t, w.finish(call, Outcome{Class: FailureRateLimited}))
	}
	return review
}

// Scenario (issue #2749, the live case of 2026-12-14): a review ran on every entry of its chain in turn, each of
// which answered and then rested; the last rests for long. Once the earlier entries rest no more, the Task goes
// back to the first of them in chain order instead of waiting on the last.
func TestATaskReturnsToTheFirstModelThatRecovered(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	review := runDownTheChain(t, w, [4]time.Duration{time.Hour, time.Hour, time.Hour, 15 * time.Hour})
	w.advance(2 * time.Hour)
	w.alive(w.node)
	created := w.schedule().Created
	require.Len(t, created, 1, "waits: %s", w.task(review.ID).WaitingReason)
	back := w.dispatchOf(created[0])
	assert.Equal(t, codexModel, back.Model)
	assert.Equal(t, review.ID, back.TaskID)
	require.NotNil(t, back.ChainEntry)
	assert.Equal(t, 1, *back.ChainEntry)
}

// Scenario (issue #2749): an entry that still rests is skipped when the Task goes back; the first one that does not
// is taken.
func TestATaskReturnsOnlyToAModelThatRestsNoMore(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	review := runDownTheChain(t, w, [4]time.Duration{5 * time.Hour, time.Hour, 5 * time.Hour, 15 * time.Hour})
	w.advance(2 * time.Hour)
	w.alive(w.node)
	created := w.schedule().Created
	require.Len(t, created, 1, "waits: %s", w.task(review.ID).WaitingReason)
	assert.Equal(t, deepseekModel, w.dispatchOf(created[0]).Model, "Codex and Hy4 still rest")
}

// Scenario (issue #2749, the live case): the last entry, an OpenRouter model, met a limit and its account was then
// turned off; the earlier ones rest no more, so the Task goes back to the first of them instead of waiting.
func TestATaskReturnsWhenTheLastEntrysAccountIsTurnedOff(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	w.gatewayAccount(OpenRouterRuntime)
	_, err := w.s.Profiles().AddProviderModels(t.Context(), "openrouter", []string{"meta/muse-ember-1.1:free"})
	require.NoError(t, err)
	review := runDownChainEndingAt(t, w, [4]time.Duration{time.Hour, time.Hour, time.Hour, 15 * time.Hour},
		"    - {runtime: omp, provider: openrouter, model: \"meta/muse-ember-1.1:free\"}\n",
		"openrouter/meta/muse-ember-1.1:free")
	require.NoError(t, w.s.DisableAccount(t.Context(), "acc_gateway_"+OpenRouterRuntime))
	w.advance(2 * time.Hour)
	w.alive(w.node)
	created := w.schedule().Created
	require.Len(t, created, 1, "waits: %s", w.task(review.ID).WaitingReason)
	assert.Equal(t, codexModel, w.dispatchOf(created[0]).Model)
}

// Scenario (issue #2749, #2724): the first entry's rest ended, but its only account waits for the owner to sign in
// again: the gateway would refuse it, so the Task goes back to the next entry that recovered.
func TestATaskDoesNotReturnToAModelWhoseAccountNeedsANewLogin(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	review := runDownTheChain(t, w, [4]time.Duration{time.Hour, time.Hour, time.Hour, 15 * time.Hour})
	v := testVault(t, w.db)
	_, err := v.Create(t.Context(), vault.NewSecret{
		Name: "codex", Kind: vault.KindOAuthTokenSet,
		Payload:              vault.Payload{vault.KeyAccessToken: "access", vault.KeyRefreshToken: "refresh"},
		AccessTokenExpiresAt: t0.Add(time.Hour),
	})
	require.NoError(t, err)
	require.NoError(t, v.MarkLoginRequired(t.Context(), "codex", 1))
	w.advance(2 * time.Hour)
	w.alive(w.node)
	created := w.schedule().Created
	require.Len(t, created, 1, "waits: %s", w.task(review.ID).WaitingReason)
	assert.Equal(t, deepseekModel, w.dispatchOf(created[0]).Model, "Codex's account needs a new login")
}

// Scenario (issue #2749): while every earlier entry rests, the Task waits and says why of each.
func TestATaskWaitsWhileEveryModelRests(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	review := runDownTheChain(t, w, [4]time.Duration{5 * time.Hour, 5 * time.Hour, 5 * time.Hour, 15 * time.Hour})
	w.advance(2 * time.Hour)
	w.alive(w.node)
	assert.Empty(t, w.schedule().Created)
	assert.Contains(t, w.task(review.ID).WaitingReason, "no account free")
}

// Scenario (issue #2749, #1917): a vendor that refused the Task stays skipped after it recovers; the Task goes back
// to the first entry of another vendor.
func TestATaskNeverReturnsToAVendorThatRefusedIt(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	_, err := w.s.Profiles().AddProviderModels(t.Context(), "codex-subscription", []string{"gpt-5.4"})
	require.NoError(t, err)
	routing := `implementer:
  broad:
    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}
    - {runtime: codex, provider: codex-subscription, model: gpt-5.4}
    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}
    - {runtime: omp, provider: opencode-go, model: deepseek-v4.1-flash}
  narrow:
    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}
    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}
  quick:
    - {runtime: claude, provider: claude-subscription, model: claude-sonnet-5-5}
architect:
  broad: [{runtime: claude, provider: claude-subscription, model: claude-opus-5-5}]
  narrow: [{runtime: claude, provider: claude-subscription, model: claude-opus-5-5}]
  quick: [{runtime: claude, provider: claude-subscription, model: claude-opus-5-5}]
explorer:
  broad: [{runtime: claude, provider: claude-subscription, model: claude-sonnet-5-5}]
  narrow: [{runtime: claude, provider: claude-subscription, model: claude-sonnet-5-5}]
  quick: [{runtime: claude, provider: claude-subscription, model: claude-sonnet-5-5}]
reviewer:
  broad:
    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}
    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}
  narrow:
    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}
    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}
  quick:
    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}
    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}
`
	require.NoError(t, w.s.Profiles().ApplyRoleRouting(t.Context(), routing))

	task := w.tasks(NewTask{Ref: "mixed", Kind: "broad", Spec: "mixed chain"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	first := w.dispatchOf(created[0])
	require.NoError(t, w.finish(w.begin(first.ID),
		Outcome{Class: FailurePolicyRefusal, Result: Result{Summary: refusalMessage}}))
	created = w.schedule().Created
	require.Len(t, created, 1)
	second := w.dispatchOf(created[0])
	require.Equal(t, "claude-subscription/claude-opus-5-5", second.Model)
	call := w.begin(second.ID)
	w.answered(second.ID, "ok", 50)
	w.gatewayCooling("/v1/messages", second.Model, t0.Add(time.Hour))
	require.NoError(t, w.finish(call, Outcome{Class: FailureRateLimited}))
	created = w.schedule().Created
	require.Len(t, created, 1)
	third := w.dispatchOf(created[0])
	require.Equal(t, deepseekModel, third.Model)
	call = w.begin(third.ID)
	w.answered(third.ID, "ok", 50)
	w.gatewayCooling(ompRoute, third.Model, t0.Add(15*time.Hour))
	require.NoError(t, w.finish(call, Outcome{Class: FailureRateLimited}))

	w.advance(2 * time.Hour)
	w.alive(w.node)
	created = w.schedule().Created
	require.Len(t, created, 1, "waits: %s", w.task(task.ID).WaitingReason)
	back := w.dispatchOf(created[0])
	assert.Equal(t, "claude-subscription/claude-opus-5-5", back.Model, "OpenAI refused the Task and stays skipped")
}
