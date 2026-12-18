package orchestration_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

func TestGoogleAIUltraProviderSeedMigration(t *testing.T) {
	t.Parallel()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	orch := orchestration.New(db, platform.SystemClock{}, platform.NewID)

	p, err := orch.Profiles().GetProvider(t.Context(), "google-ai-ultra-subscription")
	require.NoError(t, err)
	assert.Equal(t, "google-ai-ultra-subscription", p.Name)
	assert.Equal(t, profilestore.ProviderGoogleAIUltraSubscription, p.Kind)
	assert.ElementsMatch(t, []string{
		"gemini-4-hydrogen",
		"gemini-4-neon",
		"gemini-4-carbon",
		"gemini-3.5-flash-lite",
		"gemini-flash-lite-latest",
	}, p.Models)
}
