package orchestration

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Issue #2888: a Task that has not started moves past a chain entry that has no active account, as it does past a
// cooling one, instead of waiting on the first entry for good.
func TestAFreshTaskSkipsAnEntryWithNoActiveAccount(t *testing.T) {
	t.Parallel()

	w, accounts, _ := newAgyChainWorld(t, 1, "node_agy")
	require.NoError(t, w.s.DisableAccount(t.Context(), accounts[0].ID))

	task := w.tasks(NewTask{Ref: "fresh", Kind: "narrow", Spec: "work"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1, "wait: %s", w.task(task.ID).WaitingReason)
	d := w.dispatchOf(created[0])
	assert.Equal(t, task.ID, d.TaskID)
	assert.Equal(t, "claude-subscription/claude-sonnet-5-5", d.Model)
	require.NotNil(t, d.ChainEntry)
	assert.Equal(t, 2, *d.ChainEntry)
}
