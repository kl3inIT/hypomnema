package orchestration

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// banWords are agy's words for an account Google disabled, as the node reports them (issue #2401, 2026-12-08).
const banWords = "agy: agy account disabled or policy violation: This service has been disabled in this account " +
	"for violation of Terms of Service."

// newAgyOpusWorld is newAgyChainWorld whose narrow chain goes agy, then Opus, then Sonnet, so that a test sees which
// entry after agy a Task takes. Its agy node runs Claude Code too, as a node that runs agy for reviews does, so a Task
// can hand off in its worktree.
func newAgyOpusWorld(t *testing.T, accounts int) (*world, []Account, Node) {
	t.Helper()

	w, out, _ := newAgyChainWorld(t, accounts)
	agy := w.addNode("node_agy", 12, "agy", "claude")
	narrow := "  narrow:\n" +
		"    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}\n" +
		"    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}\n"
	require.NoError(t, w.s.Profiles().ApplyRoleRouting(t.Context(), strings.Replace(profilestore.DefaultRoleRouting,
		narrow, "  narrow:\n"+
			"    - {runtime: agy, provider: ag, model: gemini-4-neon-high}\n"+
			"    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}\n"+
			"    - {runtime: claude, provider: claude-subscription, model: claude-sonnet-5-5}\n", 1)))

	return w, out, agy
}

// banned ends a Dispatch as agy ends one whose account Google disabled: rate_limited, cooling code auth, no reset.
func banned(t *testing.T, w *world, dispatchID string) {
	t.Helper()
	require.NoError(t, w.finish(w.begin(dispatchID), Outcome{
		Class:  FailureRateLimited,
		Result: Result{Summary: banWords, CoolingCode: CoolingAuth},
	}))
}

func (w *world) account(id string) Account {
	w.t.Helper()
	listed, err := w.s.ListAccounts(w.t.Context())
	require.NoError(w.t, err)
	for _, a := range listed {
		if a.ID == id {
			return a
		}
	}
	w.t.Fatalf("no account %s", id)
	return Account{}
}

// Scenario (issue #2401, row 3, seen on zm on 2026-12-08): a review's first Dispatch fails at once because Google
// banned its Antigravity account. That one account is turned off with agy's words, as the Models page shows a refused
// account, and the Task's next Dispatch runs at once under the other Antigravity account, on the same entry: it
// neither waits for the banned account nor goes down its chain.
func TestABannedAccountIsTurnedOffAndTheTaskMovesToTheNextAccount(t *testing.T) {
	t.Parallel()

	w, accounts, _ := newAgyOpusWorld(t, 2)
	task := w.tasks(NewTask{Ref: "review", Kind: "narrow", Spec: "work"})[0]

	created := w.schedule().Created
	require.Len(t, created, 1)
	require.Equal(t, accounts[0].ID, w.conversation(w.dispatchOf(created[0]).ConversationID).AccountRef)
	banned(t, w, created[0])

	off := w.account(accounts[0].ID)
	assert.Equal(t, AccountDisabled, off.Status)
	assert.Equal(t, OffAccountRefused, off.OffCode)
	assert.Contains(t, off.OffReason, "violation of Terms of Service", "the vendor's words")
	assert.Equal(t, AccountActive, w.account(accounts[1].ID).Status, "only that one account")

	notices, err := w.s.Inbox().List(t.Context(), inboxstore.Filter{SourceKind: inboxstore.FromAccount}, "", 50)
	require.NoError(t, err)
	assert.Empty(t, notices.Items, "a refused account adds no Inbox item")

	next := w.schedule()
	require.Len(t, next.Created, 1, "wait: %s", w.task(task.ID).WaitingReason)
	d := w.dispatchOf(next.Created[0])
	assert.Equal(t, task.ID, d.TaskID)
	assert.Equal(t, "gemini-4-neon-high", d.Model, "the same entry, agy")
	assert.Equal(t, accounts[1].ID, w.conversation(d.ConversationID).AccountRef, "the next account")
	assert.Empty(t, next.Escalations, "no fallback: the Task stayed on its entry")
}

// Scenario (issue #2401, row 3): every Antigravity account is out, one at its quota and the other banned. The banned
// Task goes at once to the next entry of its chain, Opus, and not past it.
func TestABannedAccountWithNoOtherFreeMovesToTheNextEntry(t *testing.T) {
	t.Parallel()

	w, accounts, _ := newAgyOpusWorld(t, 2)
	quota := w.tasks(NewTask{Ref: "quota", Runtime: "agy", Model: "ag/gemini-4-neon-high", Spec: "q"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	require.Equal(t, quota.ID, w.dispatchOf(created[0]).TaskID)
	resets := t0.Add(3 * time.Hour)
	require.NoError(t, w.finish(w.begin(created[0]), Outcome{
		Class: FailureRateLimited, ResetsAt: &resets,
		Result: Result{Summary: "agy: quota exhausted", CoolingCode: CoolingUsageLimit},
	}))
	require.NoError(t, w.s.CancelTask(t.Context(), quota.ID, AddressOwner)) // else it takes account B over (#2859)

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
}

// Scenario (issue #2401, row 3): a ban is not a rate limit. Two bans in a row on the agy entry leave the third
// Antigravity account to the Task, not the next entry, and a Task pinned to agy is not held for a day: it goes on
// under the next account at once. The rest the ban leaves keeps the vendor's words, not "rate_limited".
func TestABanIsNotARateLimit(t *testing.T) {
	t.Parallel()

	t.Run("two bans in a row", func(t *testing.T) {
		t.Parallel()

		w, accounts, _ := newAgyOpusWorld(t, 3)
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

		w, accounts, _ := newAgyOpusWorld(t, 2)
		task := w.tasks(NewTask{Ref: "pinned", Runtime: "agy", Model: "ag/gemini-4-neon-high", Spec: "p"})[0]
		created := w.schedule().Created
		require.Len(t, created, 1)
		banned(t, w, created[0])
		assert.Nil(t, w.task(task.ID).NotBefore, "a ban is no rate-limit hold")

		cooldown, cooling, err := w.s.AccountCooldown(t.Context(), "antigravity", accounts[0].ID)
		require.NoError(t, err)
		require.True(t, cooling)
		assert.Equal(t, CoolingAuth, cooldown.Code)
		assert.Contains(t, cooldown.Reason, "violation of Terms of Service", "the vendor's words, not rate_limited")

		next := w.schedule().Created
		require.Len(t, next, 1, "wait: %s", w.task(task.ID).WaitingReason)
		assert.Equal(t, accounts[1].ID, w.conversation(w.dispatchOf(next[0]).ConversationID).AccountRef)
	})
}

// fillAgy places pinned agy Tasks in every slot the world's n Antigravity accounts have left beside the one Task
// already running.
func fillAgy(t *testing.T, w *world, n int) {
	t.Helper()
	made := make([]NewTask, n*agyWorkersPerAccount-1)
	for i := range made {
		made[i] = NewTask{Ref: "fill" + string(rune('a'+i)), Runtime: "agy", Model: "ag/gemini-4-neon-high", Spec: "f"}
	}
	w.tasks(made...)
	require.Len(t, w.schedule().Created, len(made))
}

// Scenario (issue #2401, row 3 and "a busy account is not a rest", the setup of zm on 2026-12-08): three Antigravity
// accounts, the Task's on the first, which Google bans while the other two run three workers each. The Task waits for
// a slot on its entry as a Task bound to no account does, saying the entry is busy, and does not go down its chain at
// once: busy accounts are not missing ones.
func TestABannedAccountsTaskWaitsForABusySiblingAsAnUnboundTaskDoes(t *testing.T) {
	t.Parallel()

	w, accounts, _ := newAgyOpusWorld(t, 3)
	task := w.tasks(NewTask{Ref: "review", Kind: "narrow", Spec: "work"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	require.Equal(t, accounts[0].ID, w.conversation(w.dispatchOf(created[0]).ConversationID).AccountRef)
	fillAgy(t, w, 3)
	banned(t, w, created[0])

	next := w.schedule()
	assert.Empty(t, next.Created, "no slot free on the entry, and not yet EntryFullWait")
	assert.Empty(t, next.Escalations, "no fallback at once")
	assert.Equal(t, "ag/gemini-4-neon-high: 3 of 3 busy on each account", w.task(task.ID).WaitingReason)
}

// Scenario (issue #2401, row 3): a Task that names an agy model loses its account to a ban. While the other accounts are
// busy it waits for them, for what ends by itself, and is not escalated as having no account; when they cool on a rate
// limit it goes down its role's chain (issue #2895).
func TestABannedAccountsPinnedTaskAfterItsSiblings(t *testing.T) {
	t.Parallel()

	t.Run("busy", func(t *testing.T) {
		t.Parallel()

		w, accounts, agy := newAgyOpusWorld(t, 3)
		task := w.tasks(NewTask{Ref: "pinned", Runtime: "agy", Model: "ag/gemini-4-neon-high", Spec: "p"})[0]
		created := w.schedule().Created
		require.Len(t, created, 1)
		require.Equal(t, accounts[0].ID, w.conversation(w.dispatchOf(created[0]).ConversationID).AccountRef)
		fillAgy(t, w, 3)
		banned(t, w, created[0])

		assert.Empty(t, w.schedule().Created)
		assert.NotEqual(t, ReasonNoAccount, w.task(task.ID).WaitingReason)

		w.advance(UnplaceableAfter)
		w.aliveAll(agy)
		for _, e := range w.schedule().Escalations {
			assert.NotEqual(t, EscalationUnplaceable, e.Kind, "busy accounts end by themselves: %+v", e)
		}
	})

	t.Run("cooling on a rate limit", func(t *testing.T) {
		t.Parallel()

		w, accounts, _ := newAgyOpusWorld(t, 2)
		w.tasks(NewTask{Ref: "pinned", Runtime: "agy", Model: "ag/gemini-4-neon-high", Spec: "p"})
		created := w.schedule().Created
		require.Len(t, created, 1)
		require.Equal(t, accounts[0].ID, w.conversation(w.dispatchOf(created[0]).ConversationID).AccountRef)
		require.NoError(t, w.s.CoolAccount(t.Context(), "antigravity", accounts[1].ID, t0.Add(time.Hour),
			CoolingRateLimit, "agy: rate limited"))
		banned(t, w, created[0])

		next := w.schedule().Created
		require.Len(t, next, 1)
		d := w.dispatchOf(next[0])
		assert.NotEqual(t, "gemini-4-neon-high", d.Model)
		assert.Equal(t, "ag/gemini-4-neon-high", d.LeftModel)
		assert.NotEmpty(t, d.LeftReason)
	})
}
