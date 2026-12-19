package orchestration

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Issue #2859: a Task whose open Conversation is bound to an account resting on usage_limit hands off in its worktree
// with handoffSpec to another free account of the same entry, or down its chain when the entry has none. A short
// rate_limit still waits on its own account, and when nothing can take the Task it keeps #2092's usage_limit reason.
func TestUsageLimitAccountHandsOffInsteadOfWaiting(t *testing.T) {
	t.Parallel()

	offerOn := func(t *testing.T, w *world, nodeID, dispatchID string) Offer {
		t.Helper()
		pending, err := w.s.NodePending(t.Context(), nodeID)
		require.NoError(t, err)
		for _, o := range pending.Offers {
			if o.DispatchID == dispatchID {
				return o
			}
		}
		t.Fatalf("no offer of %s on %s", dispatchID, nodeID)
		return Offer{}
	}

	t.Run("two accounts, B free: hands off on B in same worktree", func(t *testing.T) {
		t.Parallel()

		w, accounts, _ := newAgyOpusWorld(t, 2)
		task := w.tasks(NewTask{Ref: "fix", Kind: "narrow", Spec: "fix the bug"})[0]

		created := w.schedule().Created
		require.Len(t, created, 1)
		d1 := w.dispatchOf(created[0])
		conv1 := w.conversation(d1.ConversationID)
		require.Equal(t, accounts[0].ID, conv1.AccountRef)

		call := w.begin(d1.ID)
		_, err := w.s.AddItems(t.Context(), d1.NodeID, d1.ID, []Item{
			{Seq: 1, Kind: ItemMessage, Text: "Investigated the bug."},
		})
		require.NoError(t, err)

		resets := t0.Add(2 * time.Hour)
		require.NoError(t, w.finish(call, Outcome{
			Class:    FailureRateLimited,
			ResetsAt: &resets,
			Result:   Result{Summary: "Individual quota reached. Resets in 2h", CoolingCode: CoolingUsageLimit},
		}))
		assert.Nil(t, w.task(task.ID).NotBefore, "settle leaves hand-off to the scheduler")

		next := w.schedule()
		require.Len(t, next.Created, 1, "wait: %s", w.task(task.ID).WaitingReason)
		d2 := w.dispatchOf(next.Created[0])
		conv2 := w.conversation(d2.ConversationID)
		assert.Equal(t, task.ID, d2.TaskID)
		assert.Equal(t, "gemini-4-neon-high", d2.Model, "stays on the same entry")
		assert.Equal(t, accounts[1].ID, conv2.AccountRef, "hands off to free account B")
		assert.Equal(t, conv1.Worktree, conv2.Worktree, "keeps the same worktree")
		assert.True(t, d2.Handoff, "marked as a hand-off")
		assert.Empty(t, next.Escalations, "no fallback: stayed on its entry")

		spec := offerOn(t, w, d2.NodeID, d2.ID).Spec
		assert.True(t, strings.HasPrefix(spec, "fix the bug\n\n"+handoffIntro))
		assert.Contains(t, spec, "Investigated the bug.")
	})

	t.Run("one account only: hands off to next chain entry", func(t *testing.T) {
		t.Parallel()

		w, accounts, _ := newAgyOpusWorld(t, 1)
		task := w.tasks(NewTask{Ref: "fix", Kind: "narrow", Spec: "fix the bug"})[0]

		created := w.schedule().Created
		require.Len(t, created, 1)
		d1 := w.dispatchOf(created[0])
		conv1 := w.conversation(d1.ConversationID)
		require.Equal(t, accounts[0].ID, conv1.AccountRef)

		call := w.begin(d1.ID)
		_, err := w.s.AddItems(t.Context(), d1.NodeID, d1.ID, []Item{
			{Seq: 1, Kind: ItemMessage, Text: "Investigated the bug."},
		})
		require.NoError(t, err)

		resets := t0.Add(2 * time.Hour)
		require.NoError(t, w.finish(call, Outcome{
			Class:    FailureRateLimited,
			ResetsAt: &resets,
			Result:   Result{Summary: "Individual quota reached. Resets in 2h", CoolingCode: CoolingUsageLimit},
		}))

		next := w.schedule()
		require.Len(t, next.Created, 1, "wait: %s", w.task(task.ID).WaitingReason)
		d2 := w.dispatchOf(next.Created[0])
		conv2 := w.conversation(d2.ConversationID)
		assert.Equal(t, task.ID, d2.TaskID)
		assert.Equal(t, "claude-subscription/claude-opus-5-5", d2.Model, "moves to the next chain entry")
		assert.Equal(t, conv1.Worktree, conv2.Worktree, "keeps the same worktree")
		assert.True(t, d2.Handoff, "marked as a hand-off")

		spec := offerOn(t, w, d2.NodeID, d2.ID).Spec
		assert.True(t, strings.HasPrefix(spec, "fix the bug\n\n"+handoffIntro))
		assert.Contains(t, spec, "Investigated the bug.")
	})

	t.Run("short rate_limit: still waits on its own account", func(t *testing.T) {
		t.Parallel()

		w, accounts, agy := newAgyOpusWorld(t, 2)
		task := w.tasks(NewTask{Ref: "fix", Kind: "narrow", Spec: "fix the bug"})[0]

		created := w.schedule().Created
		require.Len(t, created, 1)
		d1 := w.dispatchOf(created[0])
		conv1 := w.conversation(d1.ConversationID)
		require.Equal(t, accounts[0].ID, conv1.AccountRef)

		resets := t0.Add(2 * time.Minute)
		require.NoError(t, w.finish(w.begin(d1.ID), Outcome{
			Class:    FailureRateLimited,
			ResetsAt: &resets,
			Result:   Result{Summary: "rate limit exceeded", CoolingCode: CoolingRateLimit},
		}))

		next := w.schedule()
		assert.Empty(t, next.Created, "short rate_limit waits on its own account")
		first, _, _ := strings.Cut(w.task(task.ID).WaitingReason, "\n")
		assert.Equal(t, ReasonAccountsCooling, first)

		w.advance(2*time.Minute + time.Second)
		w.aliveAll(agy)
		resumed := w.schedule()
		require.Len(t, resumed.Created, 1)
		d2 := w.dispatchOf(resumed.Created[0])
		assert.Equal(t, conv1.ID, d2.ConversationID, "resumes its own conversation on account A")
		assert.False(t, d2.Handoff)
	})

	t.Run("nothing can take the task: keeps usage_limit for its own account", func(t *testing.T) {
		t.Parallel()

		w, accounts, _ := newAgyOpusWorld(t, 2)
		task := w.tasks(NewTask{Ref: "fix", Kind: "narrow", Spec: "fix the bug"})[0]

		created := w.schedule().Created
		require.Len(t, created, 1)
		d1 := w.dispatchOf(created[0])
		require.Equal(t, accounts[0].ID, w.conversation(d1.ConversationID).AccountRef)

		resets := t0.Add(2 * time.Hour)
		require.NoError(t, w.finish(w.begin(d1.ID), Outcome{
			Class:    FailureRateLimited,
			ResetsAt: &resets,
			Result:   Result{Summary: "Individual quota reached. Resets in 2h", CoolingCode: CoolingUsageLimit},
		}))
		// Account B rests on an ordinary rate_limit and both later chain entries rest too, so nothing can take the
		// Task; #2092's own-account display rule still reports usage_limit rather than accounts_cooling.
		require.NoError(t, w.s.CoolAccount(t.Context(), "antigravity", accounts[1].ID, t0.Add(10*time.Minute),
			CoolingRateLimit, "rate limited"))
		w.gatewayCooling("/v1/messages", "claude-subscription/claude-opus-5-5", t0.Add(10*time.Minute))
		w.gatewayCooling("/v1/messages", "claude-subscription/claude-sonnet-5-5", t0.Add(10*time.Minute))

		next := w.schedule()
		assert.Empty(t, next.Created)
		first, _, _ := strings.Cut(w.task(task.ID).WaitingReason, "\n")
		assert.Equal(t, ReasonUsageLimit, first)
	})
}
