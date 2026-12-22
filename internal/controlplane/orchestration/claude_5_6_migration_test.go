package orchestration_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// Scenario: Hypomnema is set up from nothing. Its Claude subscription offers Opus 5.6, a Bot's default model, and
// Sonnet 5.6, in its models and in the YAML the owner edits (issue #2890).
func TestTheClaudeSubscriptionOffers56(t *testing.T) {
	t.Parallel()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	p, err := orchestration.New(db, platform.SystemClock{}, platform.NewID).Profiles().
		GetProvider(t.Context(), "claude-subscription")
	require.NoError(t, err)
	assert.Subset(t, p.Models, []string{"claude-opus-5-6", "claude-sonnet-5-6", "claude-opus-5-5", "claude-sonnet-5-5"})
	assert.Contains(t, p.Source, "claude-opus-5-6, claude-sonnet-5-6, claude-opus-5-5")
}
