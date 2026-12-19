package orchestration

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agyquota"
)

func (w *world) refuseModel(accountID, dispatchID string) {
	w.t.Helper()
	require.NoError(w.t, w.finish(w.accept(w.dispatchOf(dispatchID)), Outcome{
		Class: FailureRateLimited,
		Result: Result{
			Summary:     "agy: account " + accountID + ` does not offer model "gemini-4-neon-high"`,
			CoolingCode: CoolingRateLimit,
		},
	}))
}

// A Gemini refusal rests the Gemini quota group only: the account listing the gateway reads shows no account-wide
// rest, so a Claude request through the gateway is not refused for it (issue #2866).
func TestGroupRestStaysOffTheAccountWideRest(t *testing.T) {
	t.Parallel()

	w, accounts, _ := newAgyOpusWorld(t, 1)
	w.tasks(NewTask{Ref: "review", Kind: "narrow", Spec: "review"})

	created := w.schedule().Created
	require.Len(t, created, 1)
	w.refuseModel(accounts[0].ID, created[0])

	got := w.account(accounts[0].ID)
	assert.Nil(t, got.CoolingUntil)
	require.Contains(t, got.GroupCooling, agyquota.Gemini)
	assert.NotContains(t, got.GroupCooling, agyquota.ThirdParty)
}

// A second refusal that arrives after the first account's short rest ended goes to the third account, not back
// to the first (issue #2866).
func TestRefusalPicksAnUntriedAccountAfterTheFirstRestEnded(t *testing.T) {
	t.Parallel()

	w, accounts, _ := newAgyOpusWorld(t, 3)
	w.tasks(NewTask{Ref: "review", Kind: "narrow", Spec: "review"})

	created := w.schedule().Created
	require.Len(t, created, 1)
	w.refuseModel(accounts[0].ID, created[0])

	next := w.schedule().Created
	require.Len(t, next, 1)
	require.Equal(t, accounts[1].ID, w.conversation(w.dispatchOf(next[0]).ConversationID).AccountRef)

	w.advance(AntigravityRateLimitCooldown + 1)
	w.refuseModel(accounts[1].ID, next[0])

	third := w.schedule().Created
	require.Len(t, third, 1)
	assert.Equal(t, accounts[2].ID, w.conversation(w.dispatchOf(third[0]).ConversationID).AccountRef)
}
