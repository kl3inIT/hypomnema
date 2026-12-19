package orchestration

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario (issue #2866): an agy Dispatch fails during startup (DispatchStarting, never reached ReportStarted)
// because the account does not offer the requested model ("Unknown model ID: gemini-4-neon-high") or has no quota.
// Instead of settling start_failed and tripping the breaker on the same account, the Dispatch settles rate_limited,
// cools the account like a 429, keeps failure_count at 0, and the next pass places the Task on another free account
// of the same entry or, with only one account, on the next routing entry.
func TestStartModelOrProviderFailureCoolsAndMovesOn(t *testing.T) {
	t.Parallel()

	t.Run("two accounts: cools account and places on second account", func(t *testing.T) {
		t.Parallel()

		w, accounts, _ := newAgyOpusWorld(t, 2)
		task := w.tasks(NewTask{Ref: "review", Kind: "narrow", Spec: "review PR #1365"})[0]

		created := w.schedule().Created
		require.Len(t, created, 1)
		first := w.dispatchOf(created[0])
		require.Equal(t, "gemini-4-neon-high", first.Model)
		require.Equal(t, accounts[0].ID, w.conversation(first.ConversationID).AccountRef)

		// Node accepts the Dispatch (DispatchStarting) and reports rate_limited without ever calling ReportStarted.
		summary := "agy: account " + accounts[0].ID + ` does not offer model "gemini-4-neon-high"`
		c := w.accept(first)
		require.NoError(t, w.finish(c, Outcome{
			Class:  FailureRateLimited,
			Result: Result{Summary: summary, CoolingCode: CoolingRateLimit},
		}))

		got := w.dispatchOf(first.ID)
		assert.Equal(t, DispatchFailed, got.Status)
		assert.Equal(t, FailureRateLimited, got.FailureClass)
		require.NotNil(t, got.Result)
		assert.Contains(t, got.Result.Summary, accounts[0].ID)
		assert.Contains(t, got.Result.Summary, "gemini-4-neon-high")
		assert.Contains(t, got.Result.Summary, "does not offer")

		// Account 0 cools for the default 429 rest (RateLimitCooldown) and remains active; account 1 does not cool.
		cooldown, cooling, err := w.s.AccountCooldown(t.Context(), "antigravity", accounts[0].ID)
		require.NoError(t, err)
		require.True(t, cooling, "account 0 must cool like a 429")
		assert.Equal(t, t0.Add(RateLimitCooldown).UnixMilli(), cooldown.Until.UnixMilli())
		assert.Equal(t, CoolingRateLimit, cooldown.Code)
		assert.Contains(t, cooldown.Reason, accounts[0].ID)
		assert.Contains(t, cooldown.Reason, "gemini-4-neon-high")
		assert.Equal(t, AccountActive, w.account(accounts[0].ID).Status, "account 0 is cooled, not disabled")

		_, cooling1, err := w.s.AccountCooldown(t.Context(), "antigravity", accounts[1].ID)
		require.NoError(t, err)
		assert.False(t, cooling1)

		// Failure count does not rise (not a Task failure).
		assert.Equal(t, 0, w.task(task.ID).FailureCount)

		// Next pass places the Task on the second free account of the same entry.
		next := w.schedule()
		require.Len(t, next.Created, 1, "wait: %s", w.task(task.ID).WaitingReason)
		second := w.dispatchOf(next.Created[0])
		assert.Equal(t, task.ID, second.TaskID)
		assert.Equal(t, "gemini-4-neon-high", second.Model, "stays on the same entry with the free account")
		assert.Equal(t, accounts[1].ID, w.conversation(second.ConversationID).AccountRef)
		assert.Equal(t, 0, w.task(task.ID).FailureCount)
	})

	t.Run("one account: cools account and moves to next chain entry", func(t *testing.T) {
		t.Parallel()

		w, accounts, _ := newAgyOpusWorld(t, 1)
		task := w.tasks(NewTask{Ref: "review", Kind: "narrow", Spec: "review PR #1365"})[0]

		created := w.schedule().Created
		require.Len(t, created, 1)
		first := w.dispatchOf(created[0])
		require.Equal(t, accounts[0].ID, w.conversation(first.ConversationID).AccountRef)

		summary := "agy: account " + accounts[0].ID + ` does not offer model "gemini-4-neon-high"`
		require.NoError(t, w.finish(w.accept(first), Outcome{
			Class:  FailureRateLimited,
			Result: Result{Summary: summary, CoolingCode: CoolingRateLimit},
		}))

		cooldown, cooling, err := w.s.AccountCooldown(t.Context(), "antigravity", accounts[0].ID)
		require.NoError(t, err)
		require.True(t, cooling)
		assert.Equal(t, t0.Add(RateLimitCooldown).UnixMilli(), cooldown.Until.UnixMilli())
		assert.Equal(t, 0, w.task(task.ID).FailureCount)

		// With only one Antigravity account (now cooling), next pass falls down to the next chain entry (Opus).
		next := w.schedule()
		require.Len(t, next.Created, 1, "wait: %s", w.task(task.ID).WaitingReason)
		second := w.dispatchOf(next.Created[0])
		assert.Equal(t, task.ID, second.TaskID)
		assert.Equal(t, "claude-subscription/claude-opus-5-5", second.Model)
		assert.False(t, second.Handoff, "unstarted conversation closes never_started rather than handing off")
		assert.Equal(t, 0, w.task(task.ID).FailureCount)
	})

	t.Run("single-entry profile with two accounts: moves to second account immediately", func(t *testing.T) {
		t.Parallel()

		w, accounts := newAgyWorld(t, 2)
		task := w.tasks(NewTask{Ref: "a", Profile: "agy-worker", Spec: "a"})[0]

		created := w.schedule().Created
		require.Len(t, created, 1)
		first := w.dispatchOf(created[0])
		require.Equal(t, accounts[0].ID, w.conversation(first.ConversationID).AccountRef)

		summary := "agy: account " + accounts[0].ID + ` does not offer model "gemini-4-neon-high"`
		require.NoError(t, w.finish(w.accept(first), Outcome{
			Class:  FailureRateLimited,
			Result: Result{Summary: summary, CoolingCode: CoolingRateLimit},
		}))

		assert.Nil(t, w.task(task.ID).NotBefore, "never-started Task is not held while another account may be free")
		assert.Equal(t, 0, w.task(task.ID).FailureCount)

		next := w.schedule()
		require.Len(t, next.Created, 1, "wait: %s", w.task(task.ID).WaitingReason)
		second := w.dispatchOf(next.Created[0])
		assert.Equal(t, accounts[1].ID, w.conversation(second.ConversationID).AccountRef)
	})

	t.Run("quota start failure: cools account for usage_limit and places on second account", func(t *testing.T) {
		t.Parallel()

		w, accounts, _ := newAgyOpusWorld(t, 2)
		task := w.tasks(NewTask{Ref: "review", Kind: "narrow", Spec: "review"})[0]

		created := w.schedule().Created
		require.Len(t, created, 1)
		first := w.dispatchOf(created[0])

		require.NoError(t, w.finish(w.accept(first), Outcome{
			Class:  FailureRateLimited,
			Result: Result{Summary: "agy: quota exceeded for model", CoolingCode: CoolingUsageLimit},
		}))

		cooldown, cooling, err := w.s.AccountCooldown(t.Context(), "antigravity", accounts[0].ID)
		require.NoError(t, err)
		require.True(t, cooling)
		assert.Equal(t, t0.Add(UsageLimitCooldown).UnixMilli(), cooldown.Until.UnixMilli())
		assert.Equal(t, CoolingUsageLimit, cooldown.Code)
		assert.Equal(t, 0, w.task(task.ID).FailureCount)

		next := w.schedule()
		require.Len(t, next.Created, 1, "wait: %s", w.task(task.ID).WaitingReason)
		assert.Equal(t, accounts[1].ID, w.conversation(w.dispatchOf(next.Created[0]).ConversationID).AccountRef)
	})
}

// Guard tests (issue #2866): an ordinary start_failed keeps today's breaker behaviour without cooling any account,
// and a needs_auth start keeps blocking the Task without counting a failure or cooling the account.
func TestStartFailureGuards(t *testing.T) {
	t.Parallel()

	t.Run("ordinary start_failed counts toward breaker and does not cool account", func(t *testing.T) {
		t.Parallel()

		w, accounts, _ := newAgyOpusWorld(t, 2)
		task := w.tasks(NewTask{Ref: "review", Kind: "narrow", Spec: "work"})[0]

		created := w.schedule().Created
		require.Len(t, created, 1)
		first := w.dispatchOf(created[0])

		require.NoError(t, w.finish(w.accept(first), Outcome{
			Class:  FailureStartFailed,
			Result: Result{Summary: "agy is not on this node's PATH"},
		}))

		assert.Equal(t, 1, w.task(task.ID).FailureCount)
		_, cooling, err := w.s.AccountCooldown(t.Context(), "antigravity", accounts[0].ID)
		require.NoError(t, err)
		assert.False(t, cooling, "ordinary start_failed must not cool the account")
	})

	t.Run("needs_auth start blocks task without counting failure or cooling account", func(t *testing.T) {
		t.Parallel()

		w, accounts, _ := newAgyOpusWorld(t, 2)
		task := w.tasks(NewTask{Ref: "review", Kind: "narrow", Spec: "work"})[0]

		created := w.schedule().Created
		require.Len(t, created, 1)
		first := w.dispatchOf(created[0])

		require.NoError(t, w.finish(w.accept(first), Outcome{
			Class:  FailureNeedsAuth,
			Result: Result{Summary: "agy: Unauthorized: invalid_grant"},
		}))

		got := w.task(task.ID)
		assert.Equal(t, TaskBlocked, got.Status)
		assert.Equal(t, BlockedNeedsAuth, got.BlockedReason)
		assert.Equal(t, 0, got.FailureCount)
		_, cooling, err := w.s.AccountCooldown(t.Context(), "antigravity", accounts[0].ID)
		require.NoError(t, err)
		assert.False(t, cooling, "needs_auth must not cool the account")
	})
}
