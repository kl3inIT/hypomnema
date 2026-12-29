package subscription_test

import (
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agyquota"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
)

type agyRestWorld struct {
	*antigravityWorld
	id    string
	reset time.Time
	logs  *lockedBuffer
}

func newAgyRestWorld(t *testing.T) agyRestWorld {
	t.Helper()
	w := newAntigravityWorld(t)
	a, err := w.login()
	require.NoError(t, err)
	logs := &lockedBuffer{}
	w.subs = subscription.New(w.orch, w.vault, w.clock, slog.New(slog.NewJSONHandler(logs, nil)), w.vendor)
	return agyRestWorld{w, a.ID, w.clock.Now().Add(90 * time.Hour), logs}
}

func (w agyRestWorld) lock(group agyquota.Group, until time.Time) {
	w.t.Helper()
	err := w.orch.CoolAntigravityGroup(w.t.Context(), w.id, group, until, "quota exhausted")
	require.NoError(w.t, err)
}

func (w agyRestWorld) answer(gemini, thirdParty int, duringRead func()) {
	w.google.set(func(g *google) {
		g.onRead = func(rw http.ResponseWriter, r *http.Request) bool {
			if !strings.HasSuffix(r.URL.Path, ":retrieveUserQuotaSummary") {
				return false
			}
			if duringRead != nil {
				duringRead()
			}
			_, _ = fmt.Fprintf(rw, `{"groups":[
				{"displayName":"Gemini Models","buckets":[
					{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":%d,"resetTime":%q}
				]},
				{"displayName":"Claude and GPT models","buckets":[
					{"bucketId":"3p-weekly","window":"weekly","remainingFraction":%d,"resetTime":%q}
				]}
			]}`, gemini, w.reset.Format(time.RFC3339), thirdParty, w.reset.Format(time.RFC3339))
			return true
		}
	})
}

func (w agyRestWorld) resting(group agyquota.Group) bool {
	w.t.Helper()
	a, err := w.subs.Get(w.t.Context(), w.id)
	require.NoError(w.t, err)
	_, resting := a.GroupCooling[group]
	return resting
}

func TestEndAntigravityGroupUsageLimit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		free, exhausted    agyquota.Group
		gemini, thirdParty int
	}{
		{agyquota.Gemini, agyquota.ThirdParty, 1, 0},
		{agyquota.ThirdParty, agyquota.Gemini, 0, 1},
	} {
		t.Run(string(tc.free), func(t *testing.T) {
			t.Parallel()
			w := newAgyRestWorld(t)
			w.lock(tc.free, w.reset)
			w.lock(tc.exhausted, w.reset)
			w.answer(tc.gemini, tc.thirdParty, nil)

			var cleared []agyquota.Group
			w.subs.WithGroupWaitClearer(func(id string, group agyquota.Group) {
				assert.Equal(t, w.id, id)
				cleared = append(cleared, group)
			})
			a, err := w.subs.EndUsageLimit(t.Context(), w.id)
			require.NoError(t, err)
			require.Len(t, a.GroupCooling, 1)
			assert.Contains(t, a.GroupCooling, tc.exhausted)
			assert.Equal(t, []agyquota.Group{tc.free}, cleared)

			_, err = w.subs.EndUsageLimit(t.Context(), w.id)
			require.ErrorIs(t, err, subscription.ErrQuotaNotBack)
		})
	}
}

func TestEndAntigravityGroupUsageLimitKeepsNewRefusal(t *testing.T) {
	t.Parallel()
	w := newAgyRestWorld(t)
	w.lock(agyquota.Gemini, w.reset)
	written := make(chan error, 1)
	w.answer(1, 1, func() {
		// A new refusal can have exactly the same text and reset time.
		written <- w.orch.CoolAntigravityGroup(t.Context(), w.id, agyquota.Gemini, w.reset, "quota exhausted")
	})

	_, err := w.subs.EndUsageLimit(t.Context(), w.id)
	select {
	case writeErr := <-written:
		require.NoError(t, writeErr)
	default:
		t.Fatal("the fresh limits call did not reach the vendor")
	}
	require.ErrorIs(t, err, orchestration.ErrCooldownChanged)
	assert.True(t, w.resting(agyquota.Gemini))
}

func TestAntigravityReadingClearsGroupOncePerQuotaCycle(t *testing.T) {
	t.Parallel()
	w := newAgyRestWorld(t)
	w.lock(agyquota.Gemini, w.reset)
	w.answer(1, 0, nil)

	_, err := w.subs.Limits(t.Context(), w.id, true)
	require.NoError(t, err)
	require.False(t, w.resting(agyquota.Gemini), "a fresh reading with quota left should clear the group's rest")
	ended := w.logs.events("subscription.cooldown_ended")
	require.Len(t, ended, 1)
	assert.Equal(t, "reading", ended[0]["by"])
	assert.Equal(t, "gemini", ended[0]["quota_group"])

	w.lock(agyquota.Gemini, w.reset.Add(3*time.Minute))
	_, err = w.subs.Limits(t.Context(), w.id, true)
	require.NoError(t, err)
	require.True(t, w.resting(agyquota.Gemini), "the same quota cycle must keep a new refusal")

	w.answer(0, 0, nil)
	_, err = w.subs.Limits(t.Context(), w.id, true)
	require.NoError(t, err)
	require.True(t, w.resting(agyquota.Gemini))

	w.answer(1, 0, nil)
	_, err = w.subs.Limits(t.Context(), w.id, true)
	require.NoError(t, err)
	assert.False(t, w.resting(agyquota.Gemini), "observed exhaustion re-arms recovery")
}

func TestAntigravityRefusalReadsKeepGroupRest(t *testing.T) {
	t.Parallel()
	for _, label := range []string{"cutoff", "used up"} {
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			w := newAgyRestWorld(t)
			w.lock(agyquota.Gemini, w.reset)
			w.answer(1, 1, nil)

			check := w.subs.QuotaCutoffUntil
			if label == "used up" {
				check = w.subs.UsedUpUntil
			}
			assert.True(t, check(t.Context(), w.id, "gemini-3.8-flash-high").IsZero())
			assert.True(t, w.resting(agyquota.Gemini))
		})
	}
}

func TestManualAntigravityGroupReleaseSuppressesAutomaticRetry(t *testing.T) {
	t.Parallel()
	w := newAgyRestWorld(t)
	w.lock(agyquota.Gemini, w.reset)
	w.answer(1, 1, nil)

	_, err := w.subs.EndUsageLimit(t.Context(), w.id)
	require.NoError(t, err)
	w.lock(agyquota.Gemini, w.reset.Add(2*time.Minute))
	_, err = w.subs.Limits(t.Context(), w.id, true)
	require.NoError(t, err)
	require.True(t, w.resting(agyquota.Gemini))

	_, err = w.subs.EndUsageLimit(t.Context(), w.id)
	require.NoError(t, err, "an explicit owner retry is still allowed")
	w.lock(agyquota.Gemini, w.reset.Add(4*time.Minute))
	_, err = w.subs.Limits(t.Context(), w.id, true)
	require.NoError(t, err)
	require.True(t, w.resting(agyquota.Gemini))

	w.lock(agyquota.Gemini, w.reset.Add(24*time.Hour))
	_, err = w.subs.Limits(t.Context(), w.id, true)
	require.NoError(t, err)
	assert.False(t, w.resting(agyquota.Gemini), "a later reset starts a new quota cycle")
}
