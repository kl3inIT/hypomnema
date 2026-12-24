package orchestration

import (
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario (issue #2924, item 1): a Task's Conversation is bound to the second Antigravity account, and both rest. The
// wait is said in the words of its own account, not of the first one that rests.
func TestAWaitSaysTheWordsOfTheConversationsAccount(t *testing.T) {
	t.Parallel()
	w, accounts := newAgyWorld(t, 2)
	require.NoError(t, w.s.CoolAccount(t.Context(), "antigravity", accounts[0].ID, t0.Add(3*time.Hour),
		CoolingRateLimit, "the other account's words"))
	task := w.tasks(NewTask{Ref: "a", Profile: "agy-worker", Runtime: "agy", Spec: "work"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	d := w.dispatchOf(created[0])
	require.Equal(t, accounts[1].ID, w.conversation(d.ConversationID).AccountRef)
	require.NoError(t, w.finish(w.begin(d.ID), Outcome{
		Class:  FailureRateLimited,
		Result: Result{Summary: "the bound account's words", CoolingCode: CoolingRateLimit},
	}))

	require.Empty(t, w.schedule().Created)
	reason := w.task(task.ID).WaitingReason
	assert.Contains(t, reason, "the bound account's words")
	assert.NotContains(t, reason, "the other account's words")
}

// refused records a request of a Dispatch's key that no provider answered, under an account.
func (w *world) refused(dispatchID, id, account string, status int) {
	w.t.Helper()
	_, err := w.db.ExecContext(w.t.Context(), `
		INSERT INTO gateway_keys (id, name, key_hash, models, created_at, dispatch_id)
		VALUES (?1, ?1, ?1, '["*"]', ?2, ?3);
		INSERT INTO gateway_usage (id, key_id, model, provider, upstream_model, stream, attempts, outcome, status,
		    duration_ms, created_at, account_id)
		VALUES (?1, ?1, 'model', 'provider', 'model', 1, 1, 'upstream_error', ?4, 10, ?2, ?5);`,
		id, w.clock.Now().UnixMilli(), dispatchID, status, account)
	require.NoError(w.t, err)
}

// Scenario (issue #2924, item 2): after the sign-in refusal a later request of the Dispatch fails on another account
// for another cause. The login notice names the account whose sign-in was refused.
func TestTheLoginNoticeNamesTheAccountWhoseSignInWasRefused(t *testing.T) {
	t.Parallel()
	for _, status := range []int{401, 403} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()
			w := unusableWorld(t)
			task := w.tasks(NewTask{Ref: "a", Kind: "broad", Spec: "work"})[0]
			d := w.next()
			call := w.begin(d.ID)
			w.refused(d.ID, "refused", "acc_refused", status)
			w.advance(time.Second)
			w.refused(d.ID, "limited", "acc_limited", 429)
			w.endsNeedsAuth(call)

			told := w.escalations(task.ID, EscalationNeedsLogin)
			require.Len(t, told, 1)
			assert.Equal(t, "acc_refused", told[0]["account_ref"])
		})
	}
}

// Scenario (issue #2924, item 3): the owner signs an account in again while the Dispatch it refused is still running.
// Its old refusal does not rest it.
func TestAnAccountSignedInAgainIsNotRestedForAnOldRefusal(t *testing.T) {
	t.Parallel()
	w, accounts := newAgyWorld(t, 1)
	task := w.tasks(NewTask{Ref: "a", Profile: "agy-worker", Spec: "work"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	call := w.begin(created[0])

	w.advance(time.Minute)
	again, err := w.s.SaveAccountLogin(t.Context(), AccountLogin{
		Runtime: "antigravity", ExternalID: "a", Email: "a@example.com",
	}, func(id string) string { return "vault:account-" + id })
	require.NoError(t, err)
	require.Equal(t, accounts[0].ID, again.ID)
	w.endsNeedsAuth(call)

	_, cooling, err := w.s.AccountCooldown(t.Context(), "antigravity", accounts[0].ID)
	require.NoError(t, err)
	assert.False(t, cooling)
	assert.Equal(t, TaskReady, w.task(task.ID).Status, "the account is left to run it")
}

// Scenario (issue #2924, item 2): Anthropic says an organization is disabled with a 400, which refuses the sign-in as
// a 403 does. The notice names that account. The row is as the gateway records it.
func TestTheLoginNoticeNamesTheAccountOfADisabledOrganization(t *testing.T) {
	t.Parallel()
	w := unusableWorld(t)
	task := w.tasks(NewTask{Ref: "a", Kind: "broad", Spec: "work"})[0]
	d := w.next()
	call := w.begin(d.ID)
	w.refused(d.ID, "disabled", "acc_disabled", 400)
	_, err := w.db.ExecContext(t.Context(), `UPDATE gateway_usage
		SET provider = 'claude-subscription', error = 'This organization has been disabled.' WHERE id = 'disabled'`)
	require.NoError(t, err)
	w.advance(time.Second)
	// A later request that is only malformed says nothing of a sign-in.
	w.refused(d.ID, "malformed", "acc_other", 400)
	w.endsNeedsAuth(call)

	told := w.escalations(task.ID, EscalationNeedsLogin)
	require.Len(t, told, 1)
	assert.Equal(t, "acc_disabled", told[0]["account_ref"])
}
