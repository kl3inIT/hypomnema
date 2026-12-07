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

// Scenario (issue #2277): a worker's tool config takes its model's window from the gateway as the server wires it.
// An Antigravity provider runs agy unless switched, and agy keeps only the head of a prompt past about 192,000 bytes,
// so a model it serves reports agy's window (63,000 tokens), even one whose window the vendor's list and the copied
// table both lack; switched to the direct mode, Argon reports the gateway's 400,000.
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

	const argon, pro = "antigravity-subscription/gemini-4-argon-high", "antigravity-subscription/gemini-3.1-pro-high"
	for _, name := range []string{argon, pro} {
		_, err = gw.gateway.ApplyModel(ctx, "name: "+name+"\ntargets: [{provider: antigravity-subscription, model: "+
			name[len("antigravity-subscription/"):]+"}]\n")
		require.NoError(t, err)
	}

	for _, name := range []string{argon, pro} {
		window, _, ok := gw.workerKeys.Sizes(ctx, name)
		require.True(t, ok, name)
		assert.Equal(t, int64(63_000), window, name)
	}

	require.NoError(t, svc.SetAntigravityMode(ctx, "antigravity-subscription", orchestration.AntigravityDirect))

	window, _, ok := gw.workerKeys.Sizes(ctx, argon)
	require.True(t, ok)
	assert.Equal(t, int64(400_000), window)
}
