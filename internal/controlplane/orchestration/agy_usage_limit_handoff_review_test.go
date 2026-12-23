package orchestration

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

func usageLimited(t *testing.T, w *world, dispatchID string) {
	t.Helper()
	resets := t0.Add(2 * time.Hour)
	require.NoError(t, w.finish(w.begin(dispatchID), Outcome{
		Class:    FailureRateLimited,
		ResetsAt: &resets,
		Result:   Result{Summary: "Individual quota reached. Resets in 2h", CoolingCode: CoolingUsageLimit},
	}))
}

// Issue #2859: a Task that names its runtime and model, or whose chain has no entry after its own, still hands off to
// another account of the same entry when its account rests on usage_limit; it never waits for the reset with a free
// account at hand. With no other account, one that names its model goes down its chain (issue #2895).
func TestUsageLimitHandsOffForPinnedAndLastEntryTasks(t *testing.T) {
	t.Parallel()

	run := func(t *testing.T, w *world, accounts []Account, task NewTask) {
		t.Helper()

		created := w.tasks(task)
		first := w.schedule().Created
		require.Len(t, first, 1)
		d1 := w.dispatchOf(first[0])
		conv1 := w.conversation(d1.ConversationID)
		require.Equal(t, accounts[0].ID, conv1.AccountRef)

		usageLimited(t, w, d1.ID)
		assert.Nil(t, w.task(created[0].ID).NotBefore, "a free account may take it: not held to the reset")

		next := w.schedule()
		require.Len(t, next.Created, 1, "wait: %s", w.task(created[0].ID).WaitingReason)
		d2 := w.dispatchOf(next.Created[0])
		conv2 := w.conversation(d2.ConversationID)
		assert.Equal(t, accounts[1].ID, conv2.AccountRef)
		assert.Equal(t, d1.Model, d2.Model, "never another model")
		assert.Equal(t, conv1.Worktree, conv2.Worktree)
		assert.True(t, d2.Handoff)
	}

	t.Run("pinned runtime and model", func(t *testing.T) {
		t.Parallel()

		w, accounts, _ := newAgyOpusWorld(t, 2)
		run(t, w, accounts, NewTask{Ref: "fix", Runtime: "agy", Model: "ag/gemini-4-neon-high", Spec: "work"})
	})

	t.Run("last entry of its chain", func(t *testing.T) {
		t.Parallel()

		w, accounts, _ := newAgyChainWorld(t, 2, "node_agy")
		narrow := "  narrow:\n" +
			"    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}\n" +
			"    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}\n"
		require.NoError(t, w.s.Profiles().ApplyRoleRouting(t.Context(), strings.Replace(profilestore.DefaultRoleRouting,
			narrow, "  narrow:\n    - {runtime: agy, provider: ag, model: gemini-4-neon-high}\n", 1)))
		run(t, w, accounts, NewTask{Ref: "fix", Kind: "narrow", Spec: "work"})
	})

	t.Run("pinned, no other account: goes down its chain", func(t *testing.T) {
		t.Parallel()

		w, accounts, _ := newAgyOpusWorld(t, 1)
		w.tasks(NewTask{Ref: "fix", Runtime: "agy", Model: "ag/gemini-4-neon-high", Spec: "work"})
		first := w.schedule().Created
		require.Len(t, first, 1)
		require.Equal(t, accounts[0].ID, w.conversation(w.dispatchOf(first[0]).ConversationID).AccountRef)

		usageLimited(t, w, first[0])
		next := w.schedule().Created
		require.Len(t, next, 1)
		d := w.dispatchOf(next[0])
		assert.NotEqual(t, "gemini-4-neon-high", d.Model)
		assert.True(t, d.Handoff)
		assert.Equal(t, "ag/gemini-4-neon-high", d.LeftModel, "the owner reads which model it left (issue #2895)")
		assert.NotEmpty(t, d.LeftReason)
	})
}

// Issue #2859: with the sibling account busy, a Task bound to a usage_limit account keeps its usage_limit reason, then
// goes down its chain once it has waited EntryFullWait.
func TestUsageLimitTaskFallsDownChainWhenSiblingIsBusy(t *testing.T) {
	t.Parallel()

	w, accounts, agy := newAgyOpusWorld(t, 2)
	resumed := w.tasks(NewTask{Ref: "resumed", Kind: "narrow", Spec: "work"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	require.Equal(t, accounts[0].ID, w.conversation(w.dispatchOf(created[0]).ConversationID).AccountRef)
	gate := mergeGate()
	require.NoError(t, w.finish(w.begin(created[0]), Outcome{Gate: &gate}))

	w.tasks(NewTask{Ref: "quota", Runtime: "agy", Model: "ag/gemini-4-neon-high", Spec: "work"})
	quota := w.schedule().Created
	require.Len(t, quota, 1)
	usageLimited(t, w, quota[0])

	// The pinned quota Task hands off to B and takes one of its slots; two more fill it.
	busy := make([]NewTask, agyWorkersPerAccount-1)
	for i := range busy {
		busy[i] = NewTask{Ref: string(rune('a' + i)), Kind: "narrow", Spec: "work"}
	}
	w.tasks(busy...)
	require.Len(t, w.schedule().Created, agyWorkersPerAccount)

	open, err := w.s.ListQuestions(t.Context(), QuestionFilter{TaskID: resumed.ID})
	require.NoError(t, err)
	require.Len(t, open, 1)
	_, err = w.s.AnswerQuestion(t.Context(), open[0].ID, AddressOwner, Answer{Option: choice(0)})
	require.NoError(t, err)

	require.Empty(t, w.schedule().Created)
	assert.Equal(t, ReasonUsageLimit, strings.SplitN(w.task(resumed.ID).WaitingReason, "\n", 2)[0])

	w.advance(EntryFullWait)
	w.aliveAll(agy)
	next := w.schedule().Created
	require.Len(t, next, 1)
	d := w.dispatchOf(next[0])
	assert.Equal(t, resumed.ID, d.TaskID)
	assert.Equal(t, "claude-subscription/claude-opus-5-5", d.Model, "the next entry of its chain")
}

// Issue #2859: when the next chain entry cannot run on the node, the bound usage_limit Task keeps its reason and
// is not escalated as unplaceable.
func TestUsageLimitTaskKeepsReasonWhenChainFallbackCannotRun(t *testing.T) {
	t.Parallel()

	w, accounts, agy := newAgyChainWorld(t, 2, "node_agy")
	resumed := w.tasks(NewTask{Ref: "resumed", Kind: "narrow", Spec: "work"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	require.Equal(t, accounts[0].ID, w.conversation(w.dispatchOf(created[0]).ConversationID).AccountRef)
	gate := mergeGate()
	require.NoError(t, w.finish(w.begin(created[0]), Outcome{Gate: &gate}))

	w.tasks(NewTask{Ref: "quota", Runtime: "agy", Model: "ag/gemini-4-neon-high", Spec: "work"})
	quota := w.schedule().Created
	require.Len(t, quota, 1)
	usageLimited(t, w, quota[0])

	busy := make([]NewTask, agyWorkersPerAccount-1)
	for i := range busy {
		busy[i] = NewTask{Ref: string(rune('a' + i)), Kind: "narrow", Spec: "work"}
	}
	w.tasks(busy...)
	require.Len(t, w.schedule().Created, agyWorkersPerAccount)
	open, err := w.s.ListQuestions(t.Context(), QuestionFilter{TaskID: resumed.ID})
	require.NoError(t, err)
	require.Len(t, open, 1)
	_, err = w.s.AnswerQuestion(t.Context(), open[0].ID, AddressOwner, Answer{Option: choice(0)})
	require.NoError(t, err)
	w.schedule()

	w.advance(EntryFullWait)
	w.aliveAll(agy...)
	w.schedule()
	assert.Equal(t, ReasonUsageLimit, strings.SplitN(w.task(resumed.ID).WaitingReason, "\n", 2)[0])
	w.advance(UnplaceableAfter)
	w.aliveAll(agy...)
	for _, e := range w.schedule().Escalations {
		assert.NotEqual(t, EscalationUnplaceable, e.Kind, "%+v resumed=%s", e, resumed.ID)
	}
}
