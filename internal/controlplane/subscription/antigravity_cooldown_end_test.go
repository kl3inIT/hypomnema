package subscription_test

import (
	"fmt"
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
}

func newAgyRestWorld(t *testing.T) agyRestWorld {
	t.Helper()
	w := newAntigravityWorld(t)
	a, err := w.login()
	require.NoError(t, err)
	return agyRestWorld{w, a.ID, w.clock.Now().Add(90 * time.Hour)}
}

func (w agyRestWorld) lock(group agyquota.Group, until time.Time) {
	w.t.Helper()
	_, err := w.db.ExecContext(w.t.Context(), `
		INSERT INTO account_group_cooldowns (runtime, account_ref, quota_group, until, code, reason)
		VALUES ('antigravity', ?, ?, ?, 'usage_limit', 'quota exhausted')
		ON CONFLICT (runtime, account_ref, quota_group) DO UPDATE SET until = excluded.until
	`, w.id, group, until.UnixMilli())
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
				{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":%d,"resetTime":%q}]},
				{"displayName":"Claude and GPT models","buckets":[{"bucketId":"3p-weekly","window":"weekly","remainingFraction":%d,"resetTime":%q}]}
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
			w := newAgyRestWorld(t)
			w.lock(tc.free, w.reset)
			w.lock(tc.exhausted, w.reset)
			w.answer(tc.gemini, tc.thirdParty, nil)

			a, err := w.subs.EndUsageLimit(t.Context(), w.id)
			require.NoError(t, err)
			require.Len(t, a.GroupCooling, 1)
			assert.Contains(t, a.GroupCooling, tc.exhausted)

			_, err = w.subs.EndUsageLimit(t.Context(), w.id)
			assert.ErrorIs(t, err, subscription.ErrQuotaNotBack)
		})
	}
}

func TestEndAntigravityGroupUsageLimitKeepsNewRefusal(t *testing.T) {
	t.Parallel()
	w := newAgyRestWorld(t)
	w.lock(agyquota.Gemini, w.reset)
	w.answer(1, 1, func() { w.lock(agyquota.Gemini, w.reset.Add(time.Minute)) })

	_, err := w.subs.EndUsageLimit(t.Context(), w.id)
	assert.ErrorIs(t, err, orchestration.ErrCooldownChanged)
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
