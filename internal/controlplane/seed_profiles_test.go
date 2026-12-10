package controlplane

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// Scenario (issue #2438): each default profile version made at start is logged with its version id, version number and
// source=system so operators can identify which version the system created.
func TestSeedDefaultProfilesLogsSystemVersion(t *testing.T) {
	t.Parallel()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	svc := orchestration.New(db, platform.SystemClock{}, platform.NewID)

	var buf bytes.Buffer

	logger := slog.New(slog.NewJSONHandler(&buf, nil))

	seedDefaultProfiles(t.Context(), svc, logger)

	type logEntry struct {
		Event          string `json:"event"`
		Profile        string `json:"profile"`
		VersionID      string `json:"version_id"`
		ProfileVersion int    `json:"profile_version"`
		Source         string `json:"source"`
	}

	seen := map[string]logEntry{}

	for line := range strings.SplitSeq(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}

		var e logEntry
		require.NoError(t, json.Unmarshal([]byte(line), &e))

		if e.Event == "controlplane.default_profile" {
			seen[e.Profile] = e
		}
	}

	require.Len(t, seen, len(profilestore.Roles))

	for _, role := range profilestore.Roles {
		got, err := svc.Profiles().GetProfile(t.Context(), role)
		require.NoError(t, err)

		entry, ok := seen[role]
		require.True(t, ok, "missing log line for %s", role)
		assert.Equal(t, "system", entry.Source, role)
		assert.Equal(t, got.VersionID, entry.VersionID, role)
		assert.Equal(t, got.Version, entry.ProfileVersion, role)
		assert.Positive(t, entry.ProfileVersion, role)
	}
}
