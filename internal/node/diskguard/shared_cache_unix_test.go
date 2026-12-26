//go:build linux || darwin

package diskguard

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

func TestTrimSharedCachesEvictsOldestLRUAndProtectsRecentAndGoMod(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	isolateCacheEnv(t, root)
	nodeHome := filepath.Join(root, "node")
	wtRoot := filepath.Join(nodeHome, "worktrees")
	require.NoError(t, os.MkdirAll(wtRoot, 0o700))

	now := time.Now()
	writeAged := func(cacheName, rel string, age time.Duration) string {
		t.Helper()
		full := filepath.Join(SharedCacheDir(nodeHome, cacheName), rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o700))
		require.NoError(t, os.WriteFile(full, []byte("cached-payload"), 0o600))
		ts := now.Add(-age)
		require.NoError(t, os.Chtimes(full, ts, ts))
		return full
	}

	// Populate old entries across multiple regenerable caches (both single-file and whole-unit), a fresh (<1h) file,
	// and protected go-mod.
	oldest := writeAged("uv", filepath.Join("wheels-v8", "pypi", "oldest.whl"), 10*time.Hour)
	second := writeAged("ms-playwright", filepath.Join("chromium-1", "INSTALLATION_COMPLETE"), 6*time.Hour)
	third := writeAged("cargo", filepath.Join("registry", "cache", "index", "crate.crate"), 3*time.Hour)
	recent := writeAged("pip", filepath.Join("http", "fresh.whl"), 20*time.Minute)
	goMod := writeAged("go-mod", filepath.Join("cache", "mod.zip"), 24*time.Hour)

	// Simulate disk pressure where deleting 2 entries satisfies the shortfall (leaving the 3rd old entry).
	const (
		floor     int64 = 5 << 30
		threshold int64 = 15 << 30
		target    int64 = 20 << 30
	)
	caches := Caches{
		NodeHome:     nodeHome,
		WorktreeRoot: wtRoot,
		Logger:       slog.New(slog.DiscardHandler),
		InUse:        func([]string) (map[string]bool, bool) { return nil, true },
		measure: func(context.Context) (nodeproto.DiskSpace, int64) {
			var existing int
			for _, f := range []string{oldest, second, third} {
				if _, err := os.Stat(f); err == nil {
					existing++
				}
			}
			// Start below threshold (3 entries -> 10 GiB); after 2 deletions (1 entry -> 25 GiB >= target).
			free := int64(25<<30) - int64(existing)*(5<<30)
			return nodeproto.DiskSpace{FreeBytes: &free, FloorBytes: floor, TrimBytes: threshold}, target
		},
	}

	blocked := caches.Trim(t.Context(), func(fn func()) { fn() })
	assert.False(t, blocked)
	assert.NoFileExists(t, oldest, "oldest shared cache file must be evicted first")
	assert.NoDirExists(t, filepath.Dir(second), "second oldest shared cache unit must be evicted whole next")
	assert.FileExists(t, third, "eviction must stop once free space reaches target")
	assert.FileExists(t, recent, "files modified within 1h must never be evicted")
	assert.FileExists(t, goMod, "go-mod must remain protected")
	assert.NoDirExists(t, filepath.Dir(oldest), "empty subdirectory should be pruned")
	assert.DirExists(t, SharedCacheDir(nodeHome, "uv"), "shared cache root dir itself must remain")

	// Under sustained pressure, the remaining >1h file is evicted, while <1h and go-mod stay protected.
	caches.measure = func(context.Context) (nodeproto.DiskSpace, int64) {
		free := int64(1 << 30)
		return nodeproto.DiskSpace{FreeBytes: &free, FloorBytes: floor, TrimBytes: threshold}, target
	}
	blocked = caches.Trim(t.Context(), func(fn func()) { fn() })
	assert.True(t, blocked)
	assert.NoFileExists(t, third, "remaining >1h file must be evicted under sustained pressure")
	assert.FileExists(t, recent, "files modified within 1h must still be kept under sustained pressure")
	assert.FileExists(t, goMod, "go-mod must still be protected under sustained pressure")
}

// Issue #2961: an npm/pnpm tarball carries 1985-10-26 mtimes on its extracted files while .corepack is written at
// install time. Trimming must treat corepack/v1/<tool>/<version> as one unit aged by .corepack, never deleting inner
// files while leaving the marker behind.
func TestTrimSharedCachesKeepsFreshCorepackWith1985TarballMtimes(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	isolateCacheEnv(t, root)
	nodeHome := filepath.Join(root, "node")
	wtRoot := filepath.Join(nodeHome, "worktrees")
	require.NoError(t, os.MkdirAll(wtRoot, 0o700))

	npmEpoch := time.Date(1985, time.October, 26, 8, 15, 0, 0, time.UTC)
	verDir := filepath.Join(SharedCacheDir(nodeHome, "corepack"), "v1", "pnpm", "12.30.1")
	require.NoError(t, os.MkdirAll(filepath.Join(verDir, "bin"), 0o700))

	pkgJSON := filepath.Join(verDir, "package.json")
	pnpmBin := filepath.Join(verDir, "bin", "pnpm.mjs")
	for _, f := range []string{pkgJSON, pnpmBin} {
		require.NoError(t, os.WriteFile(f, []byte("tarball-entry"), 0o600))
		require.NoError(t, os.Chtimes(f, npmEpoch, npmEpoch))
	}
	marker := filepath.Join(verDir, ".corepack")
	require.NoError(t, os.WriteFile(marker, []byte(`{"bin":{"pnpm":"./bin/pnpm.mjs"}}`), 0o600))

	const (
		floor     int64 = 5 << 30
		threshold int64 = 15 << 30
		target    int64 = 20 << 30
	)
	caches := Caches{
		NodeHome:     nodeHome,
		WorktreeRoot: wtRoot,
		Logger:       slog.New(slog.DiscardHandler),
		InUse:        func([]string) (map[string]bool, bool) { return nil, true },
		measure: func(context.Context) (nodeproto.DiskSpace, int64) {
			free := int64(1 << 30)
			return nodeproto.DiskSpace{FreeBytes: &free, FloorBytes: floor, TrimBytes: threshold}, target
		},
	}

	_ = caches.Trim(t.Context(), func(fn func()) { fn() })
	assert.FileExists(t, marker, "fresh .corepack marker must survive")
	assert.FileExists(t, pkgJSON, "1985-mtime package.json inside fresh corepack install must survive")
	assert.FileExists(t, pnpmBin, "1985-mtime bin/pnpm.mjs inside fresh corepack install must survive")
}
