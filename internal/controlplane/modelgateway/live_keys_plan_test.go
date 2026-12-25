package modelgateway_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// Scenario: issue #2921. The reaper asks which Dispatches still have a working key at nearly every wake. It went
// through every key a Dispatch ever had; it reads the live ones from their own index, and lists the same Dispatches.
func TestDispatchesWithKeysReadTheLiveKeysAlone(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	_, err = db.ExecContext(ctx, `INSERT INTO gateway_keys (id, name, key_hash, models, created_at, dispatch_id,
		revoked_at) VALUES
		('k1', 'k1', 'h1', '["*"]', 1, 'dsp_live', NULL),
		('k2', 'k2', 'h2', '["*"]', 1, 'dsp_live', NULL),
		('k3', 'k3', 'h3', '["*"]', 1, 'dsp_revoked', 2),
		('k4', 'k4', 'h4', '["*"]', 1, NULL, NULL)`)
	require.NoError(t, err)

	r := &lastQuery{DB: db}
	ids, err := store.New(r).ListDispatchesWithGatewayKeys(ctx)
	require.NoError(t, err)
	require.Len(t, ids, 1)
	assert.Equal(t, "dsp_live", ids[0].String)

	plan := queryPlan(t, db, r)
	assert.Contains(t, plan, "USING INDEX gateway_keys_live_dispatch", plan)
	assert.NotContains(t, plan, "TEMP B-TREE")
}

// Scenario: issue #2929 with #2921. Every model request reads its key: with the Dispatch's end in the same statement,
// both rows are found by their indexes.
func TestAKeyIsReadByItsIndexes(t *testing.T) {
	t.Parallel()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	r := &lastQuery{DB: db}
	_, _ = store.New(r).GetGatewayKeyByHash(t.Context(), "hash")

	plan := queryPlan(t, db, r)
	t.Log(plan)
	assert.Contains(t, plan, "SEARCH gateway_keys USING INDEX")
	assert.Contains(t, plan, "SEARCH d USING INDEX sqlite_autoindex_dispatches_1 (id=?)")
	assert.NotContains(t, plan, "SCAN")
}
