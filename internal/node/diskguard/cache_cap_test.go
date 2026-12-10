//go:build linux || darwin

package diskguard

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeSizedEntry(t *testing.T, root string, index int, size int, age time.Duration) string {
	t.Helper()
	path := writeCacheEntry(t, root, index, age)
	require.NoError(t, os.WriteFile(path, make([]byte, size), 0o600))
	date := time.Now().Add(-age)
	require.NoError(t, os.Chtimes(path, date, date))
	return path
}

func capCaches(home string, limit int64) Caches {
	return Caches{
		Policy: Policy{FloorBytes: 1}, WorktreeRoot: home, NodeHome: home, UserHome: home,
		GoBuildCap: limit, Logger: slog.New(slog.DiscardHandler),
	}
}

// Issue #2578: the node-shared go-build cache is held to its byte ceiling although the volume has plenty of room.
func TestSharedGoBuildCacheIsTrimmedToItsCapOldestFirstKeepingRecentEntries(t *testing.T) {
	home := realTempDir(t)
	build := SharedCacheDir(home, "go-build")
	markCache(t, build, testGoReadme)
	var old []string
	for index := range 10 {
		old = append(old, writeSizedEntry(t, build, index, 1000, 24*time.Hour+time.Duration(10-index)*time.Minute))
	}
	recent := writeSizedEntry(t, build, 10, 1000, time.Hour)
	kept := filepath.Join(build, "README")

	capCaches(home, 4000).trimToCap(t.Context())

	assert.NoFileExists(t, old[0], "the oldest entry goes first")
	assert.NoFileExists(t, old[6], "entries go until the cache fits")
	assert.FileExists(t, old[7], "nothing more is taken once the cache is at its cap")
	assert.FileExists(t, old[9])
	assert.FileExists(t, recent, "an entry used in the last 2 hours is never taken, even above the cap")
	assert.FileExists(t, kept)
}

func TestSharedGoBuildCacheUnderItsCapIsLeftWhole(t *testing.T) {
	home := realTempDir(t)
	build := SharedCacheDir(home, "go-build")
	markCache(t, build, testGoReadme)
	entry := writeSizedEntry(t, build, 0, 1000, 30*24*time.Hour)

	capCaches(home, 4000).trimToCap(t.Context())

	assert.FileExists(t, entry, "a cache under its ceiling loses nothing, however old")
}

func TestSharedGoBuildCapNeverTouchesALookAlikeOrDisabledCap(t *testing.T) {
	home := realTempDir(t)
	build := SharedCacheDir(home, "go-build")
	require.NoError(t, os.MkdirAll(build, 0o700))
	unmarked := writeSizedEntry(t, build, 0, 1000, 24*time.Hour)
	capCaches(home, 10).trimToCap(t.Context())
	assert.FileExists(t, unmarked, "a directory without Go's README is not a cache")

	home = realTempDir(t)
	build = SharedCacheDir(home, "go-build")
	markCache(t, build, testGoReadme)
	entry := writeSizedEntry(t, build, 0, 1000, 24*time.Hour)
	capCaches(home, -1).trimToCap(t.Context())
	assert.FileExists(t, entry, "a negative cap turns the ceiling off")
}

func TestTrimAppliesTheCapWithoutDiskPressure(t *testing.T) {
	home := realTempDir(t)
	t.Setenv("GOCACHE", "")
	t.Setenv("GOMODCACHE", filepath.Join(home, "modules"))
	t.Setenv("GOENV", "off")
	t.Setenv("GOLANGCI_LINT_CACHE", "")
	build := SharedCacheDir(home, "go-build")
	markCache(t, build, testGoReadme)
	oldest := writeSizedEntry(t, build, 0, 3000, 48*time.Hour)
	newer := writeSizedEntry(t, build, 1, 3000, 24*time.Hour)

	caches := capCaches(home, 4000)
	assert.False(t, caches.Trim(t.Context(), func(func()) { t.Error("must not prune without disk pressure") }))

	assert.NoFileExists(t, oldest)
	assert.FileExists(t, newer)
}
