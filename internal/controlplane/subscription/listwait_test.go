package subscription_test

import (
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

	picked := make(chan pickResult, 1)

	go func() {
		token, err := w.subs.TokenFor(t.Context(), "antigravity", bothModel, session, skip...)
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

	_, arrived := holdLists(t, w, "pro", "ultra")
	w.clock.advance(time.Hour)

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
