package profilestore_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/deploy/profiles"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/storeerr"
)

// Scenario (issue #2438): a new deployment's profiles are the files', where its migrations seeded older ones.
func TestAFreshStoreGetsTheDeploymentProfiles(t *testing.T) {
	t.Parallel()

	s := newSeedStore(t)
	ctx := t.Context()

	applied, err := s.SeedDefaults(ctx, profiles.Files)
	require.NoError(t, err)
	assert.ElementsMatch(t, profilestore.Roles, appliedNames(applied))

	for _, role := range profilestore.Roles {
		raw, err := profiles.Files.ReadFile(role + ".yaml")
		require.NoError(t, err)

		want, err := profilestore.DecodeSource(string(raw))
		require.NoError(t, err)

		got, err := s.GetProfile(ctx, role)
		require.NoError(t, err)
		assert.Equal(t, want.Description, got.Description, role)
		assert.Equal(t, want.Instructions, got.Instructions, role)
		assert.NotContains(t, got.VersionID, "pfv_seed", role)
	}
}

// Scenario: a profile an operator applied is never changed, nor one an operator deleted brought back; a second start
// makes no new version.
func TestSeedingKeepsWhatTheOperatorMadeAndIsIdempotent(t *testing.T) {
	t.Parallel()

	s := newSeedStore(t)
	ctx := t.Context()

	own, _, err := s.ApplyProfile(ctx, "", "name: reviewer\ndescription: mine\ninstructions: my rules\n")
	require.NoError(t, err)

	applied, err := s.SeedDefaults(ctx, profiles.Files)
	require.NoError(t, err)
	assert.NotContains(t, appliedNames(applied), "reviewer")

	got, err := s.GetProfile(ctx, "reviewer")
	require.NoError(t, err)
	assert.Equal(t, own.VersionID, got.VersionID)
	assert.Equal(t, "my rules", got.Instructions)

	before, err := s.GetProfile(ctx, "explorer")
	require.NoError(t, err)

	applied, err = s.SeedDefaults(ctx, profiles.Files)
	require.NoError(t, err)
	assert.Empty(t, applied)

	after, err := s.GetProfile(ctx, "explorer")
	require.NoError(t, err)
	assert.Equal(t, before.VersionID, after.VersionID)
}

// Scenario (issue #2438): deleting an unused default profile removes its row completely via DeleteProfile; restarting
// and running SeedDefaults again must not resurrect it, whether it was seeded or applied by the operator.
func TestSeedingDoesNotBringBackADeletedProfile(t *testing.T) {
	t.Parallel()

	t.Run("seeded default deleted", func(t *testing.T) {
		t.Parallel()

		s := newSeedStore(t)
		ctx := t.Context()

		_, err := s.SeedDefaults(ctx, profiles.Files)
		require.NoError(t, err)

		require.NoError(t, s.DeleteProfile(ctx, "reviewer"))

		_, err = s.GetProfile(ctx, "reviewer")
		require.ErrorIs(t, err, storeerr.ErrNotFound)

		applied, err := s.SeedDefaults(ctx, profiles.Files)
		require.NoError(t, err)
		assert.Empty(t, applied)

		_, err = s.GetProfile(ctx, "reviewer")
		require.ErrorIs(t, err, storeerr.ErrNotFound)
	})

	t.Run("operator profile deleted after first start", func(t *testing.T) {
		t.Parallel()

		s := newSeedStore(t)
		ctx := t.Context()

		_, _, err := s.ApplyProfile(ctx, "", "name: explorer\ndescription: mine\ninstructions: my rules\n")
		require.NoError(t, err)

		_, err = s.SeedDefaults(ctx, profiles.Files)
		require.NoError(t, err)

		require.NoError(t, s.DeleteProfile(ctx, "explorer"))

		applied, err := s.SeedDefaults(ctx, profiles.Files)
		require.NoError(t, err)
		assert.Empty(t, applied)

		_, err = s.GetProfile(ctx, "explorer")
		require.ErrorIs(t, err, storeerr.ErrNotFound)
	})
}

func appliedNames(ps []profilestore.Profile) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.Name
	}

	return out
}
