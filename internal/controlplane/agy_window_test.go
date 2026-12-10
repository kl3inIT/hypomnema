package controlplane

import (
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// Scenario (issues #2277, #2574): a worker's tool config takes its model's window from the gateway as the server wires
// it. An Antigravity provider runs agy unless switched; agy summarizes a conversation of its own past 239,616 tokens,
// so a Claude model it serves reports 239,000 while a Gemini model reports the gateway's 400,000; switched to the
// direct mode, Claude reports 400,000 too.
func TestAnAgyServedModelsWindowReachesAWorker(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	pool, err := sqlite.OpenDB(ctx, sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = pool.Close() })

	logger := slog.New(slog.DiscardHandler)
	svc := orchestration.New(pool.WriteDB(), platform.SystemClock{}, platform.NewID)
	keyring, err := vault.ParseKeyring(keygen(t, "test"), "test")
	require.NoError(t, err)
	secrets := vault.New(pool.WriteDB(), platform.SystemClock{}, platform.NewID, keyring, nil)

	gw := initGateway(ctx, Config{}, pool, svc, secrets, logger)

	const (
		argon = "antigravity-subscription/gemini-4-argon-high"
		pro   = "antigravity-subscription/gemini-3.1-pro-high"
		opus  = "antigravity-subscription/claude-opus-5-5-high"
	)

	for _, name := range []string{argon, pro, opus} {
		_, err = gw.gateway.ApplyModel(ctx, "name: "+name+"\ntargets: [{provider: antigravity-subscription, model: "+
			name[len("antigravity-subscription/"):]+"}]\n")
		require.NoError(t, err)
	}

	for name, want := range map[string]int64{argon: 400_000, pro: 400_000, opus: 239_000} {
		window, _, ok := gw.workerKeys.Sizes(ctx, name)
		require.True(t, ok, name)
		assert.Equal(t, want, window, name)
	}

	require.NoError(t, svc.SetAntigravityMode(ctx, "antigravity-subscription", orchestration.AntigravityDirect))

	window, _, ok := gw.workerKeys.Sizes(ctx, opus)
	require.True(t, ok)
	assert.Equal(t, int64(400_000), window)
}
