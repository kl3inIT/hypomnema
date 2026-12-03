package orchestration

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// claudeSubscriptionRefused is what Claude Code prints when the organization has turned its subscription access off
// (issue #1794).
const claudeSubscriptionRefused = "Your organization has disabled Claude subscription access for Claude Code · " +
	"Use an Anthropic API key instead, or ask your admin to enable access"

func (w *world) coolingOf(id string) Account {
	w.t.Helper()

	accounts, err := w.s.ListAccounts(w.t.Context())
	require.NoError(w.t, err)

	for _, a := range accounts {
		if a.ID == id {
			return a
		}
	}

	require.FailNow(w.t, "no account "+id)

	return Account{}
}

// Scenario (issue #1794): a Dispatch ends with the refusal of the organization's subscription access. The account that
// served it rests as an auth refusal for an hour, the Task's failure count stays, and the next Dispatch takes
// another account.
func TestARefusedSubscriptionRestsTheAccountAndIsNotCounted(t *testing.T) {
	t.Parallel()

	w, held := newAccountWorld(t)
	tasks := w.tasks(
		NewTask{Ref: "a", Profile: "implementer", Spec: "a"},
		NewTask{Ref: "b", Profile: "implementer", Spec: "b"},
	)

	d, c := w.start(tasks[0].ID)
	require.NoError(t, w.finish(c, Outcome{
		Class: FailureRateLimited, Cooling: CoolingAuth, Result: Result{Summary: claudeSubscriptionRefused},
	}))
	assert.Equal(t, FailureRateLimited, w.dispatchOf(d.ID).FailureClass)
	assert.Zero(t, w.task(tasks[0].ID).FailureCount)

	rested := w.coolingOf(held.ID)
	assert.Equal(t, CoolingAuth, rested.CoolingCode)
	require.NotNil(t, rested.CoolingUntil)
	assert.Equal(t, t0.Add(AuthCooldown), *rested.CoolingUntil)

	_, err := w.create(tasks[1].ID, w.spec())
	require.ErrorIs(t, err, ErrCoolingDown)

	other := w.spec()
	other.AccountRef = w.addAccount("codex", "acct_2").ID
	_, err = w.create(tasks[1].ID, other)
	require.NoError(t, err)
}

// Scenario (issue #1794): the same refusal on the first entry of the chain: the next Dispatch goes to the next entry,
// as for a used-up limit, and the Task's failure count stays at zero however many times it happens.
func TestARefusedSubscriptionMovesTheTaskToTheNextChainEntry(t *testing.T) {
	t.Parallel()

	w := roleWorld(t)
	w.tasks(NewTask{Ref: "role", Kind: "narrow", Spec: "work"})
	created := w.schedule().Created
	require.Len(t, created, 1)
	first := w.dispatchOf(created[0])
	require.NoError(t, w.finish(w.begin(first.ID), Outcome{
		Class: FailureRateLimited, Cooling: CoolingAuth, Result: Result{Summary: claudeSubscriptionRefused},
	}))

	w.advance(time.Second)
	w.alive(w.node)
	created = w.schedule().Created
	require.Len(t, created, 1)
	assert.NotEqual(t, first.Model, w.dispatchOf(created[0]).Model, "the next entry, not the same one again")
	assert.Zero(t, w.task(first.TaskID).FailureCount)
}

// Another worker error is still counted, with or without a cooling code left over.
func TestAWorkerErrorIsStillCounted(t *testing.T) {
	t.Parallel()

	w, _ := newAccountWorld(t)
	tasks := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})
	_, c := w.start(tasks[0].ID)
	require.NoError(t, w.finish(c, Outcome{Class: FailureWorkerError, Result: Result{Summary: "boom"}}))
	assert.Equal(t, 1, w.task(tasks[0].ID).FailureCount)
}
