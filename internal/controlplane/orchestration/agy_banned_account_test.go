package orchestration

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// newAgyOpusWorld is newAgyChainWorld whose narrow chain goes agy, then Opus, then Sonnet, so that a test sees which
// entry after agy a Task takes. Its agy node runs Claude Code too, as a node that runs agy for reviews does, so a Task
// can hand off in its worktree.
func newAgyOpusWorld(t *testing.T, accounts int) (*world, []Account) {
	t.Helper()

	w, out, _ := newAgyChainWorld(t, accounts)
	w.addNode("node_agy", 12, "agy", "claude")
	narrow := "  narrow:\n" +
		"    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}\n" +
		"    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}\n"
	require.NoError(t, w.s.Profiles().ApplyRoleRouting(t.Context(), strings.Replace(profilestore.DefaultRoleRouting,
		narrow, "  narrow:\n"+
			"    - {runtime: agy, provider: ag, model: gemini-4-neon-high}\n"+
			"    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}\n"+
			"    - {runtime: claude, provider: claude-subscription, model: claude-sonnet-5-5}\n", 1)))

	return w, out
}

// banned ends a Dispatch as agy ends one whose account Google disabled: rate_limited, cooling code auth, no reset.
func banned(t *testing.T, w *world, dispatchID string) {
	t.Helper()
	require.NoError(t, w.finish(w.begin(dispatchID), Outcome{
		Class: FailureRateLimited,
		Result: Result{
			Summary:     "agy account disabled or policy violation: disabled for violation of Terms of Service",
			CoolingCode: CoolingAuth,
		},
	}))
}

// Scenario (issue #2401, cause 2): an agy Task's first Dispatch fails at once because Google banned its account
// (cooling code auth). Another Antigravity account is active and free: the Task's next Dispatch runs under it, in the
// same entry, at once. It neither waits a day for the banned account nor goes down its chain.
func TestAnAgyTaskWhoseAccountIsBannedMovesToAnotherAccount(t *testing.T) {
	t.Parallel()

	w, accounts := newAgyOpusWorld(t, 2)
	task := w.tasks(NewTask{Ref: "review", Kind: "narrow", Spec: "work"})[0]

	created := w.schedule().Created
	require.Len(t, created, 1)
	require.Equal(t, accounts[0].ID, w.conversation(w.dispatchOf(created[0]).ConversationID).AccountRef)
	banned(t, w, created[0])

	next := w.schedule()
	require.Len(t, next.Created, 1, "wait: %s", w.task(task.ID).WaitingReason)
	d := w.dispatchOf(next.Created[0])
	assert.Equal(t, task.ID, d.TaskID)
	assert.Equal(t, "gemini-4-neon-high", d.Model, "the same entry, agy")
	require.NotNil(t, d.ChainEntry)
	assert.Equal(t, 1, *d.ChainEntry)
	assert.Equal(t, accounts[1].ID, w.conversation(d.ConversationID).AccountRef, "the healthy account")
	assert.Empty(t, next.Escalations, "no fallback: the Task stayed on its entry")
	assert.Zero(t, accountCoolingAlerts(t, w), "another account is free: the ban is not escalated as the last one")
}

// accountCoolingAlerts counts the account_cooling escalations recorded: a long cooldown that left its runtime no
// free account.
func accountCoolingAlerts(t *testing.T, w *world) int {
	t.Helper()
	var n int
	require.NoError(t, w.db.QueryRowContext(t.Context(),
		`SELECT count(*) FROM events WHERE payload LIKE '%"kind":"account_cooling"%'`).Scan(&n))
	return n
}

// Scenario (issue #2401, cause 2): the owner removes the banned account while its Task waits. Its Conversation names
// an account that is gone: the Task moves to the other Antigravity account, not past it to the next entry.
func TestAnAgyTaskWhoseAccountWasRemovedMovesToAnotherAccount(t *testing.T) {
	t.Parallel()

	w, accounts := newAgyOpusWorld(t, 2)
	task := w.tasks(NewTask{Ref: "review", Kind: "narrow", Spec: "work"})[0]

	created := w.schedule().Created
	require.Len(t, created, 1)
	banned(t, w, created[0])
	require.NoError(t, w.s.RemoveAccountLogin(t.Context(), accounts[0].ID))

	next := w.schedule().Created
	require.Len(t, next, 1, "wait: %s", w.task(task.ID).WaitingReason)
	d := w.dispatchOf(next[0])
	assert.Equal(t, "gemini-4-neon-high", d.Model)
	assert.Equal(t, accounts[1].ID, w.conversation(d.ConversationID).AccountRef)
}

// Scenario (issue #2401, cause 2): every Antigravity account is out, one banned and the other at its quota. The banned
// Task goes to the next entry of its chain, Opus, and not past it.
func TestAnAgyTaskWithEveryAccountOutGoesToTheNextEntryOnly(t *testing.T) {
	t.Parallel()

	w, accounts := newAgyOpusWorld(t, 2)
	quota := w.tasks(NewTask{Ref: "quota", Runtime: "agy", Model: "ag/gemini-4-neon-high", Spec: "q"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	require.Equal(t, quota.ID, w.dispatchOf(created[0]).TaskID)
	require.Equal(t, accounts[0].ID, w.conversation(w.dispatchOf(created[0]).ConversationID).AccountRef)
	resets := t0.Add(3 * time.Hour)
	require.NoError(t, w.finish(w.begin(created[0]), Outcome{
		Class: FailureRateLimited, ResetsAt: &resets,
		Result: Result{Summary: "agy: quota exhausted", CoolingCode: CoolingUsageLimit},
	}))

	task := w.tasks(NewTask{Ref: "review", Kind: "narrow", Spec: "work"})[0]
	created = w.schedule().Created
	require.Len(t, created, 1)
	require.Equal(t, accounts[1].ID, w.conversation(w.dispatchOf(created[0]).ConversationID).AccountRef)
	banned(t, w, created[0])

	next := w.schedule().Created
	require.Len(t, next, 1, "wait: %s", w.task(task.ID).WaitingReason)
	d := w.dispatchOf(next[0])
	assert.Equal(t, task.ID, d.TaskID)
	assert.Equal(t, "claude-subscription/claude-opus-5-5", d.Model, "the next entry, never past it")
	require.NotNil(t, d.ChainEntry)
	assert.Equal(t, 2, *d.ChainEntry)
	assert.Equal(t, 1, accountCoolingAlerts(t, w), "the ban left no Antigravity account free: escalated")
}

// Scenario (issue #2401, cause 3): the owner removes an account that cools, as the banned Antigravity account was.
// No cooldown is left naming an account that is not in accounts.
func TestARemovedAccountLeavesNoCooldown(t *testing.T) {
	t.Parallel()

	w, accounts := newAgyOpusWorld(t, 2)
	w.tasks(NewTask{Ref: "review", Kind: "narrow", Spec: "work"})
	created := w.schedule().Created
	require.Len(t, created, 1)
	banned(t, w, created[0])
	_, cooling, err := w.s.AccountCooldown(t.Context(), "antigravity", accounts[0].ID)
	require.NoError(t, err)
	require.True(t, cooling)

	require.NoError(t, w.s.RemoveAccountLogin(t.Context(), accounts[0].ID))

	var orphans int
	require.NoError(t, w.db.QueryRowContext(t.Context(), "SELECT count(*) FROM account_cooldowns c "+
		"WHERE NOT EXISTS (SELECT 1 FROM accounts a WHERE a.id = c.account_ref)").Scan(&orphans))
	assert.Zero(t, orphans, "a cooldown names only an account that exists")
}

// Scenario (issue #2401, point 4): a ban comes as rate_limited with cooling code auth, from any node release. It is
// not a rate limit: it puts no rate-limit hold on the Task and is not counted in its entry's rate-limit retries. Two
// bans in a row on the agy entry leave the third Antigravity account to the Task, not the next entry; a Task pinned
// to agy is not held for the ban's day while another account is free; and the account cools for auth, in words that
// say it was refused.
func TestAnAgyBanIsNotARateLimit(t *testing.T) {
	t.Parallel()

	t.Run("two bans in a row", func(t *testing.T) {
		t.Parallel()

		w, accounts := newAgyOpusWorld(t, 3)
		task := w.tasks(NewTask{Ref: "review", Kind: "narrow", Spec: "work"})[0]
		for i := range 2 {
			created := w.schedule().Created
			require.Len(t, created, 1, "wait: %s", w.task(task.ID).WaitingReason)
			require.Equal(t, accounts[i].ID, w.conversation(w.dispatchOf(created[0]).ConversationID).AccountRef)
			banned(t, w, created[0])
			assert.Nil(t, w.task(task.ID).NotBefore, "no rate-limit hold")
		}

		next := w.schedule().Created
		require.Len(t, next, 1, "wait: %s", w.task(task.ID).WaitingReason)
		d := w.dispatchOf(next[0])
		assert.Equal(t, "gemini-4-neon-high", d.Model, "the third account, on the same entry")
		assert.Equal(t, accounts[2].ID, w.conversation(d.ConversationID).AccountRef)
	})

	t.Run("pinned to agy", func(t *testing.T) {
		t.Parallel()

		w, accounts := newAgyOpusWorld(t, 2)
		task := w.tasks(NewTask{Ref: "pinned", Runtime: "agy", Model: "ag/gemini-4-neon-high", Spec: "p"})[0]
		created := w.schedule().Created
		require.Len(t, created, 1)
		banned(t, w, created[0])
		assert.Nil(t, w.task(task.ID).NotBefore, "a ban is no rate-limit hold")

		listed, err := w.s.ListAccounts(t.Context())
		require.NoError(t, err)
		for _, a := range listed {
			if a.ID == accounts[0].ID {
				assert.Equal(t, CoolingAuth, a.CoolingCode)
				assert.Contains(t, a.CoolingReason, "violation of Terms of Service", "the words say it was a ban")
			}
		}

		next := w.schedule().Created
		require.Len(t, next, 1, "wait: %s", w.task(task.ID).WaitingReason)
		assert.Equal(t, accounts[1].ID, w.conversation(w.dispatchOf(next[0]).ConversationID).AccountRef)
	})
}
