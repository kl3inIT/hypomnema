package orchestration

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// expireSameEntryReplacement takes the Task's agy account off, places the replacement Conversation on the sibling
// agy account of the same entry, and lets that Dispatch expire before a node takes it.
func expireSameEntryReplacement(t *testing.T, w *world, task Task, accounts []Account, agy Node,
	first Dispatch,
) Dispatch {
	t.Helper()

	require.NoError(t, w.s.DisableAccount(t.Context(), accounts[0].ID))
	w.aliveAll(agy, w.node)

	replacement := w.next()
	require.Equal(t, task.ID, replacement.TaskID)
	require.Equal(t, "gemini-4-neon-high", replacement.Model)
	require.Equal(t, accounts[1].ID, w.conversation(replacement.ConversationID).AccountRef)
	require.NotEqual(t, first.ConversationID, replacement.ConversationID)
	require.Equal(t, CloseSuperseded, w.conversation(first.ConversationID).CloseReason)

	w.advance(QueueTimeout + time.Second)
	w.aliveAll(agy, w.node)
	require.Contains(t, w.reap().Expired, replacement.ID)
	require.Equal(t, CloseNeverStarted, w.conversation(replacement.ConversationID).CloseReason)
	require.Equal(t, TaskReady, w.task(task.ID).Status)

	return replacement
}

// Issue #2891: a Task whose worker already ran is not fresh when its latest Conversation was a replacement that
// expired before starting. It goes through mayHandOff, so an approved write keeps it on its entry; with no approved
// write it hands off to the next entry in its worktree.
func TestATaskWithEarlierWorkGoesThroughMayHandOffAfterAnExpiredReplacement(t *testing.T) {
	t.Parallel()

	t.Run("an approved write waits on the entry with no active account", func(t *testing.T) {
		t.Parallel()

		w, accounts, agy := newAgyOpusWorld(t, 2)
		task := w.tasks(NewTask{Ref: "role", Kind: "narrow", Spec: "work"})[0]

		first := w.next()
		require.Equal(t, "gemini-4-neon-high", first.Model)
		require.Equal(t, accounts[0].ID, w.conversation(first.ConversationID).AccountRef)

		call := w.begin(first.ID)
		w.approveRequestOf(task.ID, first.ID, task.RunID)
		reset := w.clock.Now().Add(time.Second)
		require.NoError(t, w.finish(call, Outcome{Class: FailureRateLimited, ResetsAt: &reset}))
		require.NotNil(t, w.task(task.ID).NotBefore)

		w.advance(2 * time.Second)
		w.aliveAll(agy, w.node)
		expireSameEntryReplacement(t, w, task, accounts, agy, first)

		require.NoError(t, w.s.DisableAccount(t.Context(), accounts[1].ID))
		w.aliveAll(agy, w.node)

		assert.Empty(t, w.schedule().Created, "an approved write holds the Task on its entry")
		waiting := strings.SplitN(w.task(task.ID).WaitingReason, "\n", 2)
		assert.Equal(t, ReasonNoAccount, waiting[0])
	})

	t.Run("no approved write hands off to the next entry", func(t *testing.T) {
		t.Parallel()

		w, accounts, agy := newAgyOpusWorld(t, 2)
		task := w.tasks(NewTask{Ref: "role", Kind: "narrow", Spec: "work"})[0]

		first := w.next()
		require.Equal(t, "gemini-4-neon-high", first.Model)
		require.Equal(t, accounts[0].ID, w.conversation(first.ConversationID).AccountRef)

		gate := mergeGate()
		require.NoError(t, w.finish(w.begin(first.ID), Outcome{Gate: &gate}))
		open, err := w.s.ListQuestions(t.Context(), QuestionFilter{TaskID: task.ID})
		require.NoError(t, err)
		require.Len(t, open, 1)
		_, err = w.s.AnswerQuestion(t.Context(), open[0].ID, AddressOwner, Answer{Option: choice(0)})
		require.NoError(t, err)
		require.Equal(t, TaskReady, w.task(task.ID).Status)

		replacement := expireSameEntryReplacement(t, w, task, accounts, agy, first)
		require.NoError(t, w.s.DisableAccount(t.Context(), accounts[1].ID))
		w.aliveAll(agy, w.node)

		created := w.schedule().Created
		require.Len(t, created, 1, "wait: %s", w.task(task.ID).WaitingReason)
		next := w.dispatchOf(created[0])
		assert.Equal(t, "claude-subscription/claude-opus-5-5", next.Model)
		assert.True(t, next.Handoff, "it takes the Task's work in the same worktree")
		assert.Equal(t, w.conversation(replacement.ConversationID).Worktree,
			w.conversation(next.ConversationID).Worktree)
	})
}

// Issue #2891: a Task that never started is still fresh after its first Conversation expired before starting, and
// leaves an entry with no active account without a hand-off.
func TestAFreshTaskStillSkipsAnEntryWithNoActiveAccountAfterAnExpiredDispatch(t *testing.T) {
	t.Parallel()

	w, accounts, agy := newAgyOpusWorld(t, 1)
	task := w.tasks(NewTask{Ref: "fresh", Kind: "narrow", Spec: "work"})[0]

	first := w.next()
	require.Equal(t, "gemini-4-neon-high", first.Model)
	require.Equal(t, accounts[0].ID, w.conversation(first.ConversationID).AccountRef)

	w.advance(QueueTimeout + time.Second)
	w.aliveAll(agy, w.node)
	require.Contains(t, w.reap().Expired, first.ID)
	require.Equal(t, CloseNeverStarted, w.conversation(first.ConversationID).CloseReason)
	require.Equal(t, TaskReady, w.task(task.ID).Status)

	require.NoError(t, w.s.DisableAccount(t.Context(), accounts[0].ID))
	w.aliveAll(agy, w.node)

	created := w.schedule().Created
	require.Len(t, created, 1, "wait: %s", w.task(task.ID).WaitingReason)
	next := w.dispatchOf(created[0])
	assert.Equal(t, task.ID, next.TaskID)
	assert.Equal(t, "claude-subscription/claude-opus-5-5", next.Model)
	assert.False(t, next.Handoff)
}
