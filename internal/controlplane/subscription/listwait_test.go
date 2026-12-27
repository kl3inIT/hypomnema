package subscription_test

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
)

const bothModel = "gemini-4-hydrogen-sonar"

// pickResult is what a pick gave, taken apart from the test so that one held by a list is seen.
type pickResult struct {
	id  string
	err error
}

func pickApart(t *testing.T, w *antigravityWorld, session string, skip ...string) <-chan pickResult {
	t.Helper()

	return pickModelApart(t, w, bothModel, session, skip...)
}

func pickModelApart(t *testing.T, w *antigravityWorld, model, session string, skip ...string) <-chan pickResult {
	t.Helper()

	picked := make(chan pickResult, 1)

	go func() {
		token, err := w.subs.TokenFor(t.Context(), "antigravity", model, session, skip...)
		picked <- pickResult{token.AccountID, err}
	}()

	return picked
}

func resultOf(t *testing.T, picked <-chan pickResult, why string) pickResult {
	t.Helper()

	select {
	case p := <-picked:
		return p
	case <-time.After(10 * time.Second):
		t.Fatal(why)

		return pickResult{}
	}
}

// holdLists keeps Google from answering the lists of the users until the returned func is called, and says each as it
// is asked for.
func holdLists(t *testing.T, w *antigravityWorld, users ...string) (release func(), arrived <-chan string) {
	t.Helper()

	hold, asked := make(chan struct{}), make(chan string, 8)
	release = sync.OnceFunc(func() { close(hold) })
	t.Cleanup(release)

	w.google.set(func(g *google) {
		g.arrived = asked
		for _, user := range users {
			g.holds[user] = hold
		}
	})

	return release, asked
}

func arrives(t *testing.T, arrived <-chan string) string {
	t.Helper()

	select {
	case user := <-arrived:
		return user
	case <-time.After(10 * time.Second):
		t.Fatal("no list was asked for")

		return ""
	}
}

// Scenario (issue #3018): the Pro account's list could not be read and is due again. A request for a model the Ultra
// account is known to serve is given that account while the Pro account's list is being read, and the conversation
// stays there once it is; the Pro account then serves again.
func TestAListReadAgainAfterAFailureHoldsNoRequest(t *testing.T) {
	t.Parallel()

	w := newAntigravityWorld(t)
	w.google.set(func(g *google) { g.rosterFails["pro"] = true })
	pro, ultra := twoAccounts(t, w)

	first := resultOf(t, pickApart(t, w, "talk"), "nothing held the first pick")
	require.NoError(t, first.err)
	require.Equal(t, ultra.ID, first.id)

	w.google.set(func(g *google) { g.rosterFails["pro"] = false })
	release, arrived := holdLists(t, w, "pro")
	w.clock.advance(5 * time.Minute)

	p := resultOf(t, pickApart(t, w, "talk"), "the request waited for a list that failed before")
	require.NoError(t, p.err)
	assert.Equal(t, ultra.ID, p.id)
	assert.Equal(t, "pro", arrives(t, arrived), "the list is read again all the same")

	release()
	require.Eventually(t, func() bool {
		return w.subs.Serves(t.Context(), pro.ID, bothModel)
	}, 10*time.Second, 5*time.Millisecond)

	assert.Equal(t, []string{ultra.ID}, accountsForTalk(t, w, "talk"), "the conversation keeps its account")
	assert.ElementsMatch(t, []string{pro.ID, ultra.ID}, accountsFor(t, w, bothModel, 2), "the account is back")
}

func accountsForTalk(t *testing.T, w *antigravityWorld, session string) []string {
	t.Helper()

	token, err := w.subs.TokenFor(t.Context(), "antigravity", bothModel, session)
	require.NoError(t, err)

	return []string{token.AccountID}
}

// Scenario (issue #3018): lists over an hour old are read again without holding the request that finds them so.
func TestAnOldListReadAgainHoldsNoRequest(t *testing.T) {
	t.Parallel()

	w := newAntigravityWorld(t)
	pro, ultra := twoAccounts(t, w)

	first := resultOf(t, pickApart(t, w, "talk"), "nothing held the first pick")
	require.NoError(t, first.err)

	w.clock.advance(time.Hour)

	var pauses []time.Duration

	w.subs.RefreshWithoutWaiting(&pauses)
	require.NoError(t, w.subs.RefreshDue(t.Context()), "the background refresh renews the tokens, as old as the lists")

	_, arrived := holdLists(t, w, "pro", "ultra")

	p := resultOf(t, pickApart(t, w, "talk"), "the request waited for lists that are only old")
	require.NoError(t, p.err)
	assert.Equal(t, first.id, p.id)
	assert.ElementsMatch(t, []string{"pro", "ultra"}, []string{arrives(t, arrived), arrives(t, arrived)})
	assert.Contains(t, []string{pro.ID, ultra.ID}, p.id)
}

// Scenario (issue #3018): the only account known to serve the model was tried already, or rests. The request waits for
// the other account's list, read again after a failure, as before, and goes there.
func TestARequestWithNoOtherAccountWaitsForAListReadAgain(t *testing.T) {
	t.Parallel()

	for name, rests := range map[string]bool{"tried": false, "resting": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newAntigravityWorld(t)
			w.google.set(func(g *google) { g.rosterFails["pro"] = true })
			pro, ultra := twoAccounts(t, w)

			_, ok := w.subs.ServedNames(t.Context(), "antigravity")
			require.True(t, ok)

			w.google.set(func(g *google) { g.rosterFails["pro"] = false })
			release, arrived := holdLists(t, w, "pro")
			w.clock.advance(5 * time.Minute)

			var skip []string
			if rests {
				require.NoError(t, w.subs.CoolDown(t.Context(), "antigravity", ultra.ID,
					w.clock.Now().Add(time.Hour), "rate_limit", ""))
			} else {
				skip = []string{ultra.ID}
			}

			picked := pickApart(t, w, "", skip...)
			require.Equal(t, "pro", arrives(t, arrived))
			release()

			p := resultOf(t, picked, "the pick never ended")
			require.NoError(t, p.err)
			assert.Equal(t, pro.ID, p.id)
		})
	}
}

// Scenario (issue #3018): after a start no list is known. The first request has them all read at the same time, not one
// after another.
func TestFirstListsAreReadTogether(t *testing.T) {
	t.Parallel()

	w := newAntigravityWorld(t)
	twoAccounts(t, w)

	release, arrived := holdLists(t, w, "pro", "ultra")
	picked := pickApart(t, w, "")

	assert.ElementsMatch(t, []string{"pro", "ultra"}, []string{arrives(t, arrived), arrives(t, arrived)})
	release()

	p := resultOf(t, picked, "the pick never ended")
	require.NoError(t, p.err)
}

// Scenario (issue #3018): a list that cannot be read is logged with its account, the vendor's status and how long it
// took, and nothing the vendor wrote.
func TestAListThatFailsIsLogged(t *testing.T) {
	t.Parallel()

	w := newAntigravityWorld(t)
	logs := &lockedBuffer{}
	w.subs = subscription.New(w.orch, w.vault, w.clock, slog.New(slog.NewJSONHandler(logs, nil)), w.vendor)
	w.google.set(func(g *google) { g.rosterFails["pro"] = true })
	pro, _ := twoAccounts(t, w)

	_, _ = w.subs.ServedNames(t.Context(), "antigravity")

	events := logs.events("subscription.models_failed")
	require.Len(t, events, 1)
	assert.Equal(t, pro.ID, events[0]["account_id"])
	assert.Equal(t, "antigravity", events[0]["runtime"])
	assert.InDelta(t, 503, events[0]["status"], 0)
	assert.Equal(t, "refused", events[0]["reason"])
	assert.Contains(t, events[0], "duration_ms")
	assert.NotContains(t, logs.buf.String(), "UNAVAILABLE")
}

// Scenario (review of PR #3019): the Pro account's list, an hour old, lacks a model its new one has, and another pick
// has it being read. A pick that finds no account it can use for the model waits for that read and goes to the Pro
// account, whether the Ultra account was tried, rests, or lacks the model too.
func TestAPickWithNoAccountLeftWaitsForAListBeingReadAgain(t *testing.T) {
	t.Parallel()

	const carbon, argon = "gemini-4-carbon-high", "gemini-4-argon-high"

	for name, c := range map[string]struct {
		model        string
		tried, rests bool
	}{
		"tried":           {model: carbon, tried: true},
		"resting":         {model: carbon, rests: true},
		"on no old list":  {model: argon},
		"tried and rests": {model: carbon, tried: true, rests: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newAntigravityWorld(t)
			pro, ultra := twoAccounts(t, w)

			_, ok := w.subs.ServedNames(t.Context(), "antigravity")
			require.True(t, ok)

			w.google.set(func(g *google) {
				g.rosters["pro"] = `{"models":{"gemini-4-hydrogen-sonar":{},"gemini-4-carbon-high":{},"gemini-4-argon-high":{}}}`
			})
			release, arrived := holdLists(t, w, "pro")
			w.clock.advance(time.Hour)

			first := resultOf(t, pickModelApart(t, w, carbon, ""), "the request waited for a list that is only old")
			require.NoError(t, first.err)
			require.Equal(t, ultra.ID, first.id)
			require.Equal(t, "pro", arrives(t, arrived))

			if c.rests {
				require.NoError(t, w.subs.CoolDown(t.Context(), "antigravity", ultra.ID,
					w.clock.Now().Add(time.Hour), "rate_limit", ""))
			}

			var skip []string
			if c.tried {
				skip = []string{ultra.ID}
			}

			picked := pickModelApart(t, w, c.model, "", skip...)

			select {
			case p := <-picked:
				t.Fatalf("the pick ended while the Pro account's list was being read: %+v", p)
			case <-time.After(200 * time.Millisecond):
			}

			release()

			p := resultOf(t, picked, "the pick never ended")
			require.NoError(t, p.err)
			assert.Equal(t, pro.ID, p.id)
		})
	}
}

// Scenario (review of PR #3019): every account was tried while its list is being read again. No list can add an
// account, so the request is told at once.
func TestAccountsAlreadyTriedAreNotWaitedFor(t *testing.T) {
	t.Parallel()

	w := newAntigravityWorld(t)
	pro, ultra := twoAccounts(t, w)

	_, ok := w.subs.ServedNames(t.Context(), "antigravity")
	require.True(t, ok)

	_, arrived := holdLists(t, w, "pro", "ultra")
	w.clock.advance(time.Hour)

	first := resultOf(t, pickApart(t, w, ""), "the request waited for lists that are only old")
	require.NoError(t, first.err)
	assert.ElementsMatch(t, []string{"pro", "ultra"}, []string{arrives(t, arrived), arrives(t, arrived)})

	p := resultOf(t, pickApart(t, w, "", pro.ID, ultra.ID), "the pick waited for accounts already tried")
	require.ErrorIs(t, p.err, subscription.ErrNoAccount)
}

// Scenario (review of PR #3019): the Ultra account's token is due and Google's token endpoint fails, while the Pro
// account's list is due after a failure. The pick tries the refresh once, before it waits for the list, and not again
// after: each failure lengthens the wait of the background refresh.
func TestAFailedRefreshIsTriedOnceInAPick(t *testing.T) {
	t.Parallel()

	w := newAntigravityWorld(t)
	w.google.set(func(g *google) { g.rosterFails["pro"] = true })
	twoAccounts(t, w)

	_, ok := w.subs.ServedNames(t.Context(), "antigravity")
	require.True(t, ok)

	w.google.set(func(g *google) { g.refreshDown["ultra"] = true })
	w.clock.advance(59*time.Minute + 30*time.Second) // the tokens are due, the Ultra account's list is not

	_, err := w.subs.TokenFor(t.Context(), "antigravity", "gemini-4-carbon-high", "")
	require.ErrorIs(t, err, subscription.ErrNoAccountYet)

	w.google.set(func(g *google) { assert.Equal(t, 1, g.refreshesDown) })
}

// Scenario (review of PR #3019): the only account with the model is due its one retry after Google asked for it to be
// verified, and its list is due too. Reading the list takes that retry, so the request waits for it rather than race
// it for the account, whichever request has it being read.
func TestAnAccountDueItsVerificationWaitsForItsList(t *testing.T) {
	t.Parallel()

	const carbon = "gemini-4-carbon-high"

	for name, other := range map[string]bool{"its own read": false, "another request's read": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newAntigravityWorld(t)
			_, ultra := twoAccounts(t, w)

			token, err := w.subs.TokenFor(t.Context(), "antigravity", carbon, "")
			require.NoError(t, err)

			retry, err := w.subs.NeedsVerification(t.Context(), token, "", "verify your account")
			require.NoError(t, err)
			require.False(t, retry.IsZero())

			release, arrived := holdLists(t, w, "ultra")
			w.clock.advance(time.Hour)

			if other {
				first := resultOf(t, pickApart(t, w, ""), "the request waited though the Pro account can be used")
				require.NoError(t, first.err)
				require.NotEqual(t, ultra.ID, first.id)
			}

			picked := pickModelApart(t, w, carbon, "")
			require.Equal(t, "ultra", arrives(t, arrived))

			select {
			case p := <-picked:
				t.Fatalf("the pick ended while the account's list was being read: %+v", p)
			case <-time.After(200 * time.Millisecond):
			}

			release()

			p := resultOf(t, picked, "the pick never ended")
			require.NoError(t, p.err)
			assert.Equal(t, ultra.ID, p.id)

			a, err := w.subs.Get(t.Context(), ultra.ID)
			require.NoError(t, err)
			assert.Nil(t, a.Verification)
		})
	}
}

// Scenario (review of PR #3019, round 2): a conversation is on the Ultra account, which is due its one retry after
// Google asked for it to be verified. Its list was read ten minutes ago; only the Pro account's is read again. That
// read is not the Ultra account's, so the conversation stays there at once and its pin is as it was.
func TestAnotherAccountsListDoesNotMoveAConversationDueItsVerification(t *testing.T) {
	t.Parallel()

	w := newAntigravityWorld(t)
	pro, ultra := twoAccounts(t, w)

	_, err := w.subs.TokenFor(subscription.WithAccounts(t.Context(), []string{pro.ID}), "antigravity", bothModel, "")
	require.NoError(t, err)

	w.clock.advance(50 * time.Minute)

	for _, id := range []string{pro.ID, ultra.ID} {
		_, err := w.subs.Refresh(t.Context(), id)
		require.NoError(t, err)
	}

	onUltra(t, w, pro) // reads the Ultra account's list for the first time
	markUltra(t, w)

	release, arrived := holdLists(t, w, "pro")
	w.clock.advance(10 * time.Minute)

	p := resultOf(t, pickApart(t, w, "talk"), "the request waited for another account's list")
	require.NoError(t, p.err)
	assert.Equal(t, ultra.ID, p.id)
	require.Equal(t, "pro", arrives(t, arrived))

	release()
	assert.Equal(t, []string{ultra.ID}, accountsForTalk(t, w, "talk"), "the pin was not rewritten")
}

// onUltra puts the conversation "talk" on the Ultra account.
func onUltra(t *testing.T, w *antigravityWorld, pro subscription.Account) {
	t.Helper()

	_, err := w.subs.TokenFor(t.Context(), "antigravity", bothModel, "talk", pro.ID)
	require.NoError(t, err)
}

// markUltra has Google ask for the Ultra account to be verified.
func markUltra(t *testing.T, w *antigravityWorld) {
	t.Helper()

	token, err := w.subs.TokenFor(t.Context(), "antigravity", "gemini-4-carbon-high", "")
	require.NoError(t, err)

	retry, err := w.subs.NeedsVerification(t.Context(), token, "", "verify your account")
	require.NoError(t, err)
	require.False(t, retry.IsZero())
}

// Scenario (review of PR #3019, round 2): what the pick would find of an account decides where a conversation goes,
// and is not known until the lists the request has read again are: the request waits, as it did before issue #3018,
// rather than take another account.
func TestAPickThatWouldChangeAccountsWaitsForTheLists(t *testing.T) {
	t.Parallel()

	const carbon = "gemini-4-carbon-high"

	for name, c := range map[string]struct {
		session, model string
		// begin is before the lists are an hour old, due once they are.
		begin, due func(t *testing.T, w *antigravityWorld, pro, ultra subscription.Account)
		// onPro says the Pro account is the one to pick.
		onPro bool
	}{
		"its account is due its verification and its list": {
			session: "talk", model: bothModel,
			begin: func(t *testing.T, w *antigravityWorld, pro, _ subscription.Account) {
				t.Helper()
				onUltra(t, w, pro)
				markUltra(t, w)
			},
		},
		"its account's old list lacks the model": {
			session: "talk", model: carbon, onPro: true,
			begin: func(t *testing.T, w *antigravityWorld, _, ultra subscription.Account) {
				t.Helper()

				_, err := w.subs.TokenFor(t.Context(), "antigravity", bothModel, "talk", ultra.ID)
				require.NoError(t, err)
				w.google.set(func(g *google) { g.rosters["pro"] = ultraRoster })
			},
		},
		"its account's token cannot be renewed once": {
			session: "talk", model: bothModel,
			begin: func(t *testing.T, w *antigravityWorld, pro, _ subscription.Account) {
				t.Helper()
				onUltra(t, w, pro)
			},
			due: func(t *testing.T, w *antigravityWorld, pro, _ subscription.Account) {
				t.Helper()

				_, err := w.subs.Refresh(t.Context(), pro.ID)
				require.NoError(t, err)
				w.google.set(func(g *google) {
					g.refreshDown["ultra"] = true
					g.onRefresh = func(context.Context) {
						time.Sleep(50 * time.Millisecond) // the pick, if it does not wait, joins the read's refresh
						g.refreshDown["ultra"] = g.refreshesDown == 0
					}
				})
			},
		},
		"its account is in reserve and the other may not be": {
			session: "talk", model: carbon, onPro: true,
			begin: func(t *testing.T, w *antigravityWorld, pro, _ subscription.Account) {
				t.Helper()
				onUltra(t, w, pro)
				w.google.set(func(g *google) { g.rosters["pro"] = ultraRoster })
			},
			due: func(_ *testing.T, w *antigravityWorld, _, ultra subscription.Account) {
				w.subs.NoteQuota(ultra.ID, 0.05)
			},
		},
		"it is new and only an account in reserve is known": {
			session: "new", model: carbon, onPro: true,
			begin: func(_ *testing.T, w *antigravityWorld, _, _ subscription.Account) {
				w.google.set(func(g *google) { g.rosters["pro"] = ultraRoster })
			},
			due: func(_ *testing.T, w *antigravityWorld, _, ultra subscription.Account) {
				w.subs.NoteQuota(ultra.ID, 0.05)
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newAntigravityWorld(t)
			pro, ultra := twoAccounts(t, w)

			_, ok := w.subs.ServedNames(t.Context(), "antigravity")
			require.True(t, ok)

			c.begin(t, w, pro, ultra)
			w.clock.advance(time.Hour)

			if c.due != nil {
				c.due(t, w, pro, ultra)
			}

			release, _ := holdLists(t, w, "pro", "ultra")
			picked := pickModelApart(t, w, c.model, c.session)

			select {
			case p := <-picked:
				t.Fatalf("the pick ended while the lists were being read: %+v", p)
			case <-time.After(200 * time.Millisecond):
			}

			release()

			want := ultra.ID
			if c.onPro {
				want = pro.ID
			}

			p := resultOf(t, picked, "the pick never ended")
			require.NoError(t, p.err)
			assert.Equal(t, want, p.id)
		})
	}
}
