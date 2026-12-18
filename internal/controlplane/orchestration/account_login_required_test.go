package orchestration

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
)

// seedAccountSecrets creates a real vault secret for each account, normalizing its secret_ref to a valid vault name
// (matching subscription.secretName's dash form) when a test fixture used an underscore id.
func seedAccountSecrets(t *testing.T, w *world, accounts []Account) *vault.Service {
	t.Helper()

	v := testVault(t, w.db)
	for i, a := range accounts {
		name, ok := vault.NameFromRef(a.SecretRef)
		require.True(t, ok, "account %s has no vault secret_ref", a.ID)
		if strings.Contains(name, "_") {
			name = strings.ReplaceAll(name, "_", "-")
			ref := vault.Ref(name)
			_, err := w.db.ExecContext(t.Context(), `UPDATE accounts SET secret_ref = ? WHERE id = ?`, ref, a.ID)
			require.NoError(t, err)
			accounts[i].SecretRef = ref
		}

		_, err := v.Create(t.Context(), vault.NewSecret{
			Name: name, Kind: vault.KindOAuthTokenSet,
			Payload: vault.Payload{
				vault.KeyAccessToken:  "access-" + a.ID,
				vault.KeyRefreshToken: "refresh-" + a.ID,
			},
			AccessTokenExpiresAt: t0.Add(time.Hour),
		})
		require.NoError(t, err)
	}

	return v
}

func markAccountLoginRequired(t *testing.T, v *vault.Service, a Account) {
	t.Helper()

	name, ok := vault.NameFromRef(a.SecretRef)
	require.True(t, ok)
	require.NoError(t, v.MarkLoginRequired(t.Context(), name, 1))
}

func resignInAccount(t *testing.T, v *vault.Service, a Account) {
	t.Helper()

	name, ok := vault.NameFromRef(a.SecretRef)
	require.True(t, ok)

	_, err := v.RotateTokenSet(t.Context(), name, vault.Refreshed{
		Payload: vault.Payload{
			vault.KeyAccessToken:  "new-access-" + a.ID,
			vault.KeyRefreshToken: "new-refresh-" + a.ID,
		},
		AccessTokenExpiresAt: t0.Add(2 * time.Hour),
	})
	require.NoError(t, err)
}

// Scenario (issue #2724): two Antigravity accounts, the first marked login required in the vault. Placement skips the
// login-required account and places Tasks only on the usable account, and a direct CreateDispatch naming it is refused.
func TestPlacementSkipsLoginRequiredAccount(t *testing.T) {
	t.Parallel()

	w, accounts := newAgyWorld(t, 2)
	v := seedAccountSecrets(t, w, accounts)
	markAccountLoginRequired(t, v, accounts[0])

	made := w.tasks(
		NewTask{Ref: "a", Profile: "agy-worker", Spec: "a"},
		NewTask{Ref: "b", Profile: "agy-worker", Spec: "b"},
	)

	created := w.schedule().Created
	require.Len(t, created, 2)
	for _, id := range created {
		d := w.dispatchOf(id)
		assert.Equal(t, accounts[1].ID, w.conversation(d.ConversationID).AccountRef,
			"login-required account %s must never be chosen", accounts[0].ID)
	}

	// Direct CreateDispatch must also refuse the login-required account through checkAccount.
	nodes, err := w.s.ListNodes(t.Context())
	require.NoError(t, err)
	var agyNodeID string
	for _, n := range nodes {
		if n.Name == "node_agy" {
			agyNodeID = n.ID
			break
		}
	}
	require.NotEmpty(t, agyNodeID)

	direct := w.tasks(NewTask{Ref: "c", Profile: "agy-worker", Spec: "c"})[0]
	_, err = w.s.CreateDispatch(t.Context(), direct.ID, DispatchSpec{
		NodeID: agyNodeID, Worktree: "/work/c", Runtime: "agy", AccountRef: accounts[0].ID,
	})
	require.ErrorIs(t, err, ErrUnavailable)
	assert.Contains(t, err.Error(), "login")

	_ = made
}

// Scenario (issue #2724): only one Antigravity account exists and it is login required.
// - A pinned Task waits with WaitingReason "login_required", counting no start failure.
// - A role-chained Task moves to the next chain entry without counting a start failure.
// - After a new sign-in (new secret version without login required), the account is usable again with no manual reset.
func TestOnlyLoginRequiredAccountWaitsOrFallsBackThenRecoversOnSignIn(t *testing.T) {
	t.Parallel()

	t.Run("pinned waits then recovers on new sign-in", func(t *testing.T) {
		t.Parallel()

		w, accounts := newAgyWorld(t, 1)
		v := seedAccountSecrets(t, w, accounts)
		markAccountLoginRequired(t, v, accounts[0])

		task := w.tasks(NewTask{Ref: "a", Profile: "agy-worker", Spec: "a"})[0]

		out := w.schedule()
		assert.Empty(t, out.Created, "must not place on a login-required account")
		got := w.task(task.ID)
		assert.Equal(t, TaskReady, got.Status)
		assert.Equal(t, "login_required", got.WaitingReason)
		assert.Zero(t, got.FailureCount, "no start failure counted")

		// A new sign-in writes a new secret version without login_required_at: usable again with no manual reset.
		resignInAccount(t, v, accounts[0])

		next := w.schedule()
		require.Len(t, next.Created, 1, "wait: %s", w.task(task.ID).WaitingReason)
		d := w.dispatchOf(next.Created[0])
		assert.Equal(t, task.ID, d.TaskID)
		assert.Equal(t, accounts[0].ID, w.conversation(d.ConversationID).AccountRef)
	})

	t.Run("chained task moves to next entry with no start failure", func(t *testing.T) {
		t.Parallel()

		w, accounts, _ := newAgyOpusWorld(t, 1)
		v := seedAccountSecrets(t, w, accounts)
		markAccountLoginRequired(t, v, accounts[0])

		task := w.tasks(NewTask{Ref: "review", Kind: "narrow", Spec: "work"})[0]

		out := w.schedule()
		require.Len(t, out.Created, 1, "wait: %s", w.task(task.ID).WaitingReason)
		d := w.dispatchOf(out.Created[0])
		assert.Equal(t, task.ID, d.TaskID)
		assert.Equal(t, "claude-subscription/claude-opus-5-5", d.Model, "moved to the next chain entry")
		assert.Zero(t, w.task(task.ID).FailureCount, "no start failure counted")
	})

	t.Run("open conversation hands off when its account becomes login required", func(t *testing.T) {
		t.Parallel()

		w, accounts, _ := newAgyOpusWorld(t, 2)
		v := seedAccountSecrets(t, w, accounts)

		task := w.tasks(NewTask{Ref: "review", Kind: "narrow", Spec: "work"})[0]
		first := w.schedule().Created
		require.Len(t, first, 1)
		require.Equal(t, accounts[0].ID, w.conversation(w.dispatchOf(first[0]).ConversationID).AccountRef)

		// Finish first dispatch so the Conversation stays open, then follow up after account 0 becomes login required.
		require.NoError(t, w.finish(w.begin(first[0]), success("done")))
		markAccountLoginRequired(t, v, accounts[0])
		_, err := w.s.FollowUpTask(t.Context(), task.ID, AddressOwner, "please check one more thing")
		require.NoError(t, err)

		next := w.schedule()
		require.Len(t, next.Created, 1, "wait: %s", w.task(task.ID).WaitingReason)
		d := w.dispatchOf(next.Created[0])
		assert.Equal(t, accounts[1].ID, w.conversation(d.ConversationID).AccountRef,
			"open conversation must hand off to the usable sibling account")
	})
}

// Scenario (issue #2724): a queued Dispatch whose account gave no credentials is withdrawn: it counts no failure, its
// account rests, and the Task falls to the next entry of its chain.
func TestWithdrawOfferFallsToNextEntryWithoutFailure(t *testing.T) {
	t.Parallel()

	w, accounts, _ := newAgyOpusWorld(t, 1)
	task := w.tasks(NewTask{Ref: "review", Kind: "narrow", Spec: "work"})[0]
	first := w.schedule().Created
	require.Len(t, first, 1)
	require.Equal(t, accounts[0].ID, w.conversation(w.dispatchOf(first[0]).ConversationID).AccountRef)

	require.NoError(t, w.s.WithdrawOffer(t.Context(), first[0], "the login is no longer accepted"))
	assert.Equal(t, DispatchExpired, w.dispatchOf(first[0]).Status)
	assert.Zero(t, w.task(task.ID).FailureCount)

	next := w.schedule().Created
	require.Len(t, next, 1, "wait: %s", w.task(task.ID).WaitingReason)
	assert.Equal(t, "claude-subscription/claude-opus-5-5", w.dispatchOf(next[0]).Model)
	assert.Zero(t, w.task(task.ID).FailureCount)
}

// Scenario (issue #2734 item 1): profile availability reports login_required with no cooling-until time when every
// account of its runtime needs a new sign-in, and never lets a login-required account's synthetic 24h rest leak into
// AvailableAt when a sibling account is cooling or busy.
func TestProfileAvailabilityForLoginRequiredAccounts(t *testing.T) {
	t.Parallel()

	t.Run("all accounts login required reports login_required without At and recovers on sign-in", func(t *testing.T) {
		t.Parallel()

		w, accounts := newAgyWorld(t, 1)
		v := seedAccountSecrets(t, w, accounts)
		markAccountLoginRequired(t, v, accounts[0])

		got, err := w.s.Profiles().GetProfile(t.Context(), "agy-worker")
		require.NoError(t, err)
		assert.Equal(t, &profilestore.Availability{Reason: ReasonLoginRequired}, got.Availability)

		resignInAccount(t, v, accounts[0])

		got, err = w.s.Profiles().GetProfile(t.Context(), "agy-worker")
		require.NoError(t, err)
		assert.Equal(t, &profilestore.Availability{Available: true}, got.Availability)
	})

	t.Run("login-required sibling does not mask a later real cooldown", func(t *testing.T) {
		t.Parallel()

		w, accounts := newAgyWorld(t, 2)
		v := seedAccountSecrets(t, w, accounts)
		markAccountLoginRequired(t, v, accounts[0])

		resets := t0.Add(48 * time.Hour)
		err := w.s.CoolAccount(t.Context(), "antigravity", accounts[1].ID, resets, CoolingUsageLimit, "weekly limit")
		require.NoError(t, err)

		got, err := w.s.Profiles().GetProfile(t.Context(), "agy-worker")
		require.NoError(t, err)
		assert.Equal(t, &profilestore.Availability{Reason: ReasonAccountsCooling, At: &resets}, got.Availability)
	})

	t.Run("login-required sibling does not give a cooling time when the usable account is busy", func(t *testing.T) {
		t.Parallel()

		w, accounts := newAgyWorld(t, 2)
		v := seedAccountSecrets(t, w, accounts)
		markAccountLoginRequired(t, v, accounts[0])

		w.tasks(
			NewTask{Ref: "a", Profile: "agy-worker", Spec: "a"},
			NewTask{Ref: "b", Profile: "agy-worker", Spec: "b"},
			NewTask{Ref: "c", Profile: "agy-worker", Spec: "c"},
		)
		require.Len(t, w.schedule().Created, 3)

		got, err := w.s.Profiles().GetProfile(t.Context(), "agy-worker")
		require.NoError(t, err)
		assert.Equal(t, &profilestore.Availability{Reason: ReasonAccountsCooling}, got.Availability)
	})
}
