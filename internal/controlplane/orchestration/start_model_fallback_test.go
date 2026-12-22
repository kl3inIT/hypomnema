package orchestration

import (
	"testing"
	"time"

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

		// Account 0 cools for the default Antigravity 429 rest (30s) on the gemini quota group and remains active;
		// account 1 and the 3p quota group do not cool.
		cooldown, cooling, err := w.s.AccountCooldownForModel(
			t.Context(), "antigravity", accounts[0].ID, "gemini-4-neon-high",
		)
		require.NoError(t, err)
		require.True(t, cooling, "account 0 must cool like a 429 for gemini")
		assert.Equal(t, t0.Add(AntigravityRateLimitCooldown).UnixMilli(), cooldown.Until.UnixMilli())
		assert.Equal(t, CoolingRateLimit, cooldown.Code)
		assert.Contains(t, cooldown.Reason, accounts[0].ID)
		assert.Contains(t, cooldown.Reason, "gemini-4-neon-high")
		assert.Equal(t, AccountActive, w.account(accounts[0].ID).Status, "account 0 is cooled, not disabled")

		_, cooling3P, err := w.s.AccountCooldownForModel(t.Context(), "antigravity", accounts[0].ID, "claude-opus-4-6")
		require.NoError(t, err)
		assert.False(t, cooling3P, "gemini refusal must not cool the 3p quota group")

		_, cooling1, err := w.s.AccountCooldownForModel(t.Context(), "antigravity", accounts[1].ID, "gemini-4-neon-high")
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

		cooldown, cooling, err := w.s.AccountCooldownForModel(
			t.Context(), "antigravity", accounts[0].ID, "gemini-4-neon-high",
		)
		require.NoError(t, err)
		require.True(t, cooling)
		assert.Equal(t, t0.Add(AntigravityRateLimitCooldown).UnixMilli(), cooldown.Until.UnixMilli())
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

		cooldown, cooling, err := w.s.AccountCooldownForModel(
			t.Context(), "antigravity", accounts[0].ID, "gemini-4-neon-high",
		)
		require.NoError(t, err)
		require.True(t, cooling)
		assert.Equal(t, t0.Add(UsageLimitCooldown).UnixMilli(), cooldown.Until.UnixMilli())
		assert.Equal(t, CoolingUsageLimit, cooldown.Code)
		assert.Equal(t, 0, w.task(task.ID).FailureCount)

		next := w.schedule()
		require.Len(t, next.Created, 1, "wait: %s", w.task(task.ID).WaitingReason)
		assert.Equal(t, accounts[1].ID, w.conversation(w.dispatchOf(next.Created[0]).ConversationID).AccountRef)
	})

	t.Run("auth start failure: cools account and moves to second account without blocking", func(t *testing.T) {
		t.Parallel()

		w, accounts, _ := newAgyOpusWorld(t, 2)
		task := w.tasks(NewTask{Ref: "review", Kind: "narrow", Spec: "review"})[0]

		created := w.schedule().Created
		require.Len(t, created, 1)
		first := w.dispatchOf(created[0])
		require.Equal(t, accounts[0].ID, w.conversation(first.ConversationID).AccountRef)

		require.NoError(t, w.finish(w.accept(first), Outcome{
			Class:  FailureRateLimited,
			Result: Result{Summary: "agy: 401 Unauthorized: invalid_grant", CoolingCode: CoolingAuth},
		}))

		gotTask := w.task(task.ID)
		assert.Equal(t, TaskReady, gotTask.Status)
		assert.Equal(t, BlockedNone, gotTask.BlockedReason)
		assert.Equal(t, 0, gotTask.FailureCount)

		cooldown, cooling, err := w.s.AccountCooldown(t.Context(), "antigravity", accounts[0].ID)
		require.NoError(t, err)
		require.True(t, cooling)
		assert.Equal(t, CoolingAuth, cooldown.Code)

		next := w.schedule()
		require.Len(t, next.Created, 1, "wait: %s", w.task(task.ID).WaitingReason)
		assert.Equal(t, accounts[1].ID, w.conversation(w.dispatchOf(next.Created[0]).ConversationID).AccountRef)
	})

	t.Run("quota group isolation: gemini refusal cools gemini 30s without cooling 3p opus", func(t *testing.T) {
		t.Parallel()

		w, accounts := newAgyWorld(t, 1)
		_, err := w.s.Profiles().AddProviderModels(t.Context(), "ag", []string{"claude-opus-4-6"})
		require.NoError(t, err)
		gemTask := w.tasks(NewTask{Ref: "gem", Profile: "agy-worker", Model: "ag/gemini-4-neon-high", Spec: "gem"})[0]

		created := w.schedule().Created
		require.Len(t, created, 1)
		first := w.dispatchOf(created[0])
		require.Equal(t, accounts[0].ID, w.conversation(first.ConversationID).AccountRef)

		summary := "agy: account " + accounts[0].ID + ` does not offer model "gemini-4-neon-high"`
		require.NoError(t, w.finish(w.accept(first), Outcome{
			Class:  FailureRateLimited,
			Result: Result{Summary: summary, CoolingCode: CoolingRateLimit},
		}))

		// Another Gemini Task waits because the gemini quota group is cooling on account 0 for 30s.
		gemNext := w.schedule()
		assert.Empty(t, gemNext.Created, "gemini task must wait while gemini group cools")
		assert.Equal(t, ReasonAccountsCooling+"\ngemini-4-neon-high: "+summary+"\ngemini-4-neon-high: "+pinnedWait,
			w.task(gemTask.ID).WaitingReason)

		// A 3P (Claude Opus) Task on agy runs immediately on account 0 because only gemini cooled.
		opusTask := w.tasks(NewTask{Ref: "opus", Profile: "agy-worker", Model: "ag/claude-opus-4-6", Spec: "opus"})[0]
		opusNext := w.schedule()
		require.Len(t, opusNext.Created, 1, "opus wait: %s", w.task(opusTask.ID).WaitingReason)
		opusDispatch := w.dispatchOf(opusNext.Created[0])
		assert.Equal(t, opusTask.ID, opusDispatch.TaskID)
		assert.Equal(t, accounts[0].ID, w.conversation(opusDispatch.ConversationID).AccountRef)

		// After 30s (Antigravity 429 default rest), Gemini is free again without waiting a full minute.
		w.advance(30 * time.Second)
		require.NoError(t, w.s.NodeHeartbeat(t.Context(), first.NodeID))
		gemRetry := w.schedule()
		require.Len(t, gemRetry.Created, 1, "gemini should be free after 30s; wait: %s", w.task(gemTask.ID).WaitingReason)
		assert.Equal(t, gemTask.ID, w.dispatchOf(gemRetry.Created[0]).TaskID)
	})

	t.Run("three accounts: tries third free account before falling back to next entry", func(t *testing.T) {
		t.Parallel()

		w, accounts, _ := newAgyOpusWorld(t, 3)
		task := w.tasks(NewTask{Ref: "review", Kind: "narrow", Spec: "review PR #1365"})[0]

		// First two accounts fail startup on gemini-4-neon-high.
		for i := range 2 {
			created := w.schedule().Created
			require.Len(t, created, 1, "attempt %d wait: %s", i, w.task(task.ID).WaitingReason)
			d := w.dispatchOf(created[0])
			require.Equal(t, "gemini-4-neon-high", d.Model)
			require.Equal(t, accounts[i].ID, w.conversation(d.ConversationID).AccountRef)

			summary := "agy: account " + accounts[i].ID + ` does not offer model "gemini-4-neon-high"`
			require.NoError(t, w.finish(w.accept(d), Outcome{
				Class:  FailureRateLimited,
				Result: Result{Summary: summary, CoolingCode: CoolingRateLimit},
			}))
		}

		// Third free account of the same entry must be tried before falling back to Claude via gateway.
		thirdPass := w.schedule()
		require.Len(t, thirdPass.Created, 1, "wait: %s", w.task(task.ID).WaitingReason)
		third := w.dispatchOf(thirdPass.Created[0])
		assert.Equal(t, "gemini-4-neon-high", third.Model, "must stay on agy entry while a 3rd account is free")
		assert.Equal(t, accounts[2].ID, w.conversation(third.ConversationID).AccountRef)

		// Once the third account also refuses, placement falls back to the next chain entry (Opus via gateway).
		summary := "agy: account " + accounts[2].ID + ` does not offer model "gemini-4-neon-high"`
		require.NoError(t, w.finish(w.accept(third), Outcome{
			Class:  FailureRateLimited,
			Result: Result{Summary: summary, CoolingCode: CoolingRateLimit},
		}))

		fourthPass := w.schedule()
		require.Len(t, fourthPass.Created, 1, "wait: %s", w.task(task.ID).WaitingReason)
		fourth := w.dispatchOf(fourthPass.Created[0])
		assert.Equal(t, "claude-subscription/claude-opus-5-5", fourth.Model)
		assert.Equal(t, 0, w.task(task.ID).FailureCount)
	})

	t.Run("follow-up startup refusal: hands off to second free account preserving work", func(t *testing.T) {
		t.Parallel()

		w, accounts, _ := newAgyOpusWorld(t, 2)
		task := w.tasks(NewTask{Ref: "review", Kind: "narrow", Spec: "initial work"})[0]

		// First turn starts and succeeds on account 0, leaving an open Conversation with a CLI session.
		created := w.schedule().Created
		require.Len(t, created, 1)
		first := w.dispatchOf(created[0])
		firstConv := w.conversation(first.ConversationID)
		require.Equal(t, accounts[0].ID, firstConv.AccountRef)
		require.NoError(t, w.finish(w.begin(first.ID), success("done part 1")))

		// A follow-up arrives and is scheduled on the open Conversation (account 0).
		_, err := w.s.FollowUpTask(t.Context(), task.ID, AddressOwner, "please also fix tests")
		require.NoError(t, err)
		followPass := w.schedule()
		require.Len(t, followPass.Created, 1)
		second := w.dispatchOf(followPass.Created[0])
		require.Equal(t, first.ConversationID, second.ConversationID)
		require.NotEmpty(t, second.FollowUpID)

		// Follow-up fails during startup (DispatchStarting -> FailureRateLimited, never reached ReportStarted).
		summary := "agy: account " + accounts[0].ID + ` does not offer model "gemini-4-neon-high"`
		require.NoError(t, w.finish(w.accept(second), Outcome{
			Class:  FailureRateLimited,
			Result: Result{Summary: summary, CoolingCode: CoolingRateLimit},
		}))

		// Next pass hands off in the same worktree to the second free account, preserving the follow-up.
		next := w.schedule()
		require.Len(t, next.Created, 1, "wait: %s", w.task(task.ID).WaitingReason)
		third := w.dispatchOf(next.Created[0])
		thirdConv := w.conversation(third.ConversationID)
		assert.Equal(t, accounts[1].ID, thirdConv.AccountRef)
		assert.Equal(t, firstConv.Worktree, thirdConv.Worktree)
		assert.True(t, third.Handoff, "must hand off to preserve prior Conversation work")
		assert.Equal(t, second.FollowUpID, third.FollowUpID)
		assert.Equal(t, ConversationClosed, w.conversation(first.ConversationID).Status)
		assert.Equal(t, 0, w.task(task.ID).FailureCount)
	})
}

// Guard tests (issue #2866): an ordinary start_failed keeps today's breaker behavior without cooling any account,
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

	t.Run("needs_auth start rests the account and moves on without counting a failure", func(t *testing.T) {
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
		assert.Equal(t, TaskReady, got.Status)
		assert.Equal(t, 0, got.FailureCount)
		cooldown, cooling, err := w.s.AccountCooldown(t.Context(), "antigravity", accounts[0].ID)
		require.NoError(t, err)
		require.True(t, cooling, "no other Task is sent to it meanwhile")
		assert.Equal(t, CoolingAuth, cooldown.Code)
		assert.Equal(t, t0.Add(NeedsAuthCooldown).UnixMilli(), cooldown.Until.UnixMilli())
		assert.Equal(t, AccountActive, w.account(accounts[0].ID).Status, "it is not taken out of use")
	})
}
