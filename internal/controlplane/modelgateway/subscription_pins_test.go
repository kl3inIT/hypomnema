package modelgateway_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

// Scenario (issue #2547): the gateway's store keeps the newest pin of each key, an older write changing nothing,
// and removes the pins of a kind last used before a moment, leaving the other kind.
func TestSubscriptionPinsKeepTheNewestAndForgetTheOld(t *testing.T) {
	t.Parallel()

	g := newGateway(t)
	ctx := t.Context()
	t0 := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)

	save := func(kind, key, account string, at time.Time) {
		t.Helper()
		require.NoError(t, g.SaveSubscriptionPin(ctx, modelgateway.SubscriptionPin{
			Runtime: "claude", Kind: kind, Key: key, AccountID: account, UsedAt: at,
		}))
	}

	save("session", "claude:key-1", "acc_a", t0)
	save("session", "claude:key-1", "acc_b", t0.Add(time.Minute))
	save("session", "claude:key-1", "acc_a", t0.Add(30*time.Second))
	save("session", "claude:key-old", "acc_a", t0.Add(-31*24*time.Hour))
	save("prefix", "d1", "acc_a", t0.Add(-2*time.Hour))

	require.NoError(t, g.ForgetSubscriptionPins(ctx, "session", t0.Add(-30*24*time.Hour)))

	pins, err := g.SubscriptionPins(ctx)
	require.NoError(t, err)
	assert.ElementsMatch(t, []modelgateway.SubscriptionPin{
		{Runtime: "claude", Kind: "session", Key: "claude:key-1", AccountID: "acc_b", UsedAt: t0.Add(time.Minute)},
		{Runtime: "claude", Kind: "prefix", Key: "d1", AccountID: "acc_a", UsedAt: t0.Add(-2 * time.Hour)},
	}, pins)

	require.NoError(t, g.ForgetSubscriptionPins(ctx, "prefix", t0.Add(-time.Hour)))

	pins, err = g.SubscriptionPins(ctx)
	require.NoError(t, err)
	assert.Len(t, pins, 1)
}
