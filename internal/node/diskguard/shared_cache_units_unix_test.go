//go:build linux || darwin

package diskguard

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

func setupSharedCacheTest(t *testing.T, inUse func([]string) (map[string]bool, bool)) (string, Caches, *bytes.Buffer) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	isolateCacheEnv(t, root)
	nodeHome := filepath.Join(root, "node")
	wtRoot := filepath.Join(nodeHome, "worktrees")
	require.NoError(t, os.MkdirAll(wtRoot, 0o700))

	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	const (
		floor     int64 = 5 << 30
		threshold int64 = 15 << 30
		target    int64 = 20 << 30
	)
	caches := Caches{
		NodeHome:     nodeHome,
		WorktreeRoot: wtRoot,
		Logger:       logger,
		InUse:        inUse,
		measure: func(context.Context) (nodeproto.DiskSpace, int64) {
			free := int64(1 << 30)
			return nodeproto.DiskSpace{FreeBytes: &free, FloorBytes: floor, TrimBytes: threshold}, target
		},
	}
	return nodeHome, caches, &logs
}

func writeFileAt(t *testing.T, path, content string, ts time.Time) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	if !ts.IsZero() {
		require.NoError(t, os.Chtimes(path, ts, ts))
	}
}

func TestTrimSharedCachesOldCorepackGoesWholeAndInUseStays(t *testing.T) {
	old := time.Now().Add(-4 * time.Hour)
	npmEpoch := time.Date(1985, time.October, 26, 8, 15, 0, 0, time.UTC)

	var usedDir string
	nodeHome, caches, _ := setupSharedCacheTest(t, func(dirs []string) (map[string]bool, bool) {
		res := make(map[string]bool)
		for _, d := range dirs {
			if d == usedDir {
				res[d] = true
			}
		}
		return res, true
	})

	// Old unused corepack install goes whole.
	oldVer := filepath.Join(SharedCacheDir(nodeHome, "corepack"), "v1", "pnpm", "11.0.0")
	writeFileAt(t, filepath.Join(oldVer, "bin", "pnpm.mjs"), "old", npmEpoch)
	writeFileAt(t, filepath.Join(oldVer, ".corepack"), `{"bin":{"pnpm":"./bin/pnpm.mjs"}}`, old)

	// Old but in-use corepack install stays whole.
	usedDir = filepath.Join(SharedCacheDir(nodeHome, "corepack"), "v1", "pnpm", "12.0.0")
	writeFileAt(t, filepath.Join(usedDir, "bin", "pnpm.mjs"), "used", npmEpoch)
	writeFileAt(t, filepath.Join(usedDir, ".corepack"), `{"bin":{"pnpm":"./bin/pnpm.mjs"}}`, old)

	// In-progress download folder stays untouched.
	inProgress := filepath.Join(SharedCacheDir(nodeHome, "corepack"), "v1", "corepack-12345-deadbeef")
	writeFileAt(t, filepath.Join(inProgress, "bin", "pnpm.mjs"), "dl", npmEpoch)

	_ = caches.Trim(t.Context(), func(fn func()) { fn() })

	assert.NoDirExists(t, oldVer, "old unused corepack version must be removed whole")
	assert.FileExists(t, filepath.Join(usedDir, "bin", "pnpm.mjs"), "in-use corepack version must stay")
	assert.FileExists(t, filepath.Join(usedDir, ".corepack"), "in-use corepack marker must stay")
	assert.FileExists(t, filepath.Join(inProgress, "bin", "pnpm.mjs"), "in-progress corepack temp dir must stay")
}

func TestTrimSharedCachesSkipsUnitsWhenInUseUnknown(t *testing.T) {
	old := time.Now().Add(-4 * time.Hour)
	nodeHome, caches, _ := setupSharedCacheTest(t, func([]string) (map[string]bool, bool) {
		return nil, false
	})

	oldVer := filepath.Join(SharedCacheDir(nodeHome, "corepack"), "v1", "pnpm", "11.0.0")
	writeFileAt(t, filepath.Join(oldVer, "bin", "pnpm.mjs"), "old", old)
	writeFileAt(t, filepath.Join(oldVer, ".corepack"), `{"bin":{"pnpm":"./bin/pnpm.mjs"}}`, old)

	pipFile := filepath.Join(SharedCacheDir(nodeHome, "pip"), "http", "entry")
	writeFileAt(t, pipFile, "cached", old)

	_ = caches.Trim(t.Context(), func(fn func()) { fn() })

	assert.DirExists(t, oldVer, "whole unit must not be evicted when process use is unknown")
	assert.NoFileExists(t, pipFile, "single-file cache still trims when process use is unknown")
}

func TestSharedCacheCrashTrashCleanedAtStartAndBeforeTrim(t *testing.T) {
	nodeHome, caches, _ := setupSharedCacheTest(t, func([]string) (map[string]bool, bool) { return nil, true })

	// Leftover trashed units from a crash between Rename and Remove.
	corepackTrash := filepath.Join(SharedCacheDir(nodeHome, "corepack"), "v1", "pnpm", sharedCacheTrashPrefix+"rm_1")
	uvPyTrash := filepath.Join(SharedCacheDir(nodeHome, "uv-python"), sharedCacheTrashPrefix+"rm_2")
	uvArchTrash := filepath.Join(SharedCacheDir(nodeHome, "uv"), "archive-v0", sharedCacheTrashPrefix+"rm_3")
	for _, d := range []string{corepackTrash, uvPyTrash, uvArchTrash} {
		writeFileAt(t, filepath.Join(d, "sub", "file"), "leftover", time.Now())
	}

	caches.RepairSharedCaches(t.Context())
	assert.NoDirExists(t, corepackTrash)
	assert.NoDirExists(t, uvPyTrash)
	assert.NoDirExists(t, uvArchTrash)

	// Also cleaned before a trim.
	pwTrash := filepath.Join(SharedCacheDir(nodeHome, "ms-playwright"), sharedCacheTrashPrefix+"rm_4")
	writeFileAt(t, filepath.Join(pwTrash, "chrome"), "leftover", time.Now())
	_ = caches.Trim(t.Context(), func(fn func()) { fn() })
	assert.NoDirExists(t, pwTrash)
}

func TestRepairSharedCachesCorepackAndUVPython(t *testing.T) {
	var usedDir string
	nodeHome, caches, logs := setupSharedCacheTest(t, func(dirs []string) (map[string]bool, bool) {
		res := make(map[string]bool)
		for _, d := range dirs {
			if d == usedDir {
				res[d] = true
			}
		}
		return res, true
	})

	// 1. Corepack: broken (marker present, bin/pnpm.mjs gone) -> removed + 1 log line.
	cpBroken := filepath.Join(SharedCacheDir(nodeHome, "corepack"), "v1", "pnpm", "12.30.1")
	writeFileAt(t, filepath.Join(cpBroken, ".corepack"), `{"bin":{"pnpm":"./bin/pnpm.mjs"}}`, time.Now())
	writeFileAt(t, filepath.Join(cpBroken, "pnpm-native"), "native", time.Now())

	// 2. Corepack: healthy -> stays.
	cpHealthy := filepath.Join(SharedCacheDir(nodeHome, "corepack"), "v1", "pnpm", "12.14.0")
	writeFileAt(t, filepath.Join(cpHealthy, ".corepack"), `{"bin":{"pnpm":"./bin/pnpm.mjs"}}`, time.Now())
	writeFileAt(t, filepath.Join(cpHealthy, "bin", "pnpm.mjs"), "ok", time.Now())

	// 3. Corepack: unknown layout (an array for a tool corepack has none for, or no .corepack) -> stays.
	cpArray := filepath.Join(SharedCacheDir(nodeHome, "corepack"), "v1", "newtool", "4.5.0")
	writeFileAt(t, filepath.Join(cpArray, ".corepack"),
		`{"locator":{"name":"newtool","reference":"4.5.0"},"bin":["newtool"]}`, time.Now())
	cpNoMarker := filepath.Join(SharedCacheDir(nodeHome, "corepack"), "v1", "pnpm", "9.0.0")
	writeFileAt(t, filepath.Join(cpNoMarker, "package.json"), "{}", time.Now())

	// 4. Corepack: in-progress temp dir -> stays.
	cpTemp := filepath.Join(SharedCacheDir(nodeHome, "corepack"), "v1", "corepack-999-abcdef01")
	writeFileAt(t, filepath.Join(cpTemp, ".corepack"), `{"bin":{"pnpm":"./bin/pnpm.mjs"}}`, time.Now())

	// 5. uv-python: broken (bin/python -> python3.12, bin/python3.12 missing) -> removed + 1 log line.
	pyBroken := filepath.Join(SharedCacheDir(nodeHome, "uv-python"), "cpython-3.12.16-linux-x86_64-gnu")
	require.NoError(t, os.MkdirAll(filepath.Join(pyBroken, "bin"), 0o700))
	require.NoError(t, os.Symlink("python3.12", filepath.Join(pyBroken, "bin", "python")))
	require.NoError(t, os.Symlink("python3.12", filepath.Join(pyBroken, "bin", "python3")))

	// 6. uv-python: healthy -> stays.
	pyHealthy := filepath.Join(SharedCacheDir(nodeHome, "uv-python"), "cpython-3.11.18-linux-x86_64-gnu")
	writeFileAt(t, filepath.Join(pyHealthy, "bin", "python3.11"), "elf", time.Now())
	require.NoError(t, os.Symlink("python3.11", filepath.Join(pyHealthy, "bin", "python")))

	// 7. uv-python: in-progress under .temp -> stays.
	pyTemp := filepath.Join(SharedCacheDir(nodeHome, "uv-python"), ".temp", "extract-1")
	require.NoError(t, os.MkdirAll(filepath.Join(pyTemp, "bin"), 0o700))
	require.NoError(t, os.Symlink("python3.13", filepath.Join(pyTemp, "bin", "python")))

	// 8. uv-python: unknown layout (no bin dir) -> stays.
	pyUnknown := filepath.Join(SharedCacheDir(nodeHome, "uv-python"), "custom-layout")
	writeFileAt(t, filepath.Join(pyUnknown, "README"), "unknown", time.Now())

	// 9. uv-python: broken but in-use -> stays.
	usedDir = filepath.Join(SharedCacheDir(nodeHome, "uv-python"), "cpython-3.10.0-linux-x86_64-gnu")
	require.NoError(t, os.MkdirAll(filepath.Join(usedDir, "bin"), 0o700))
	require.NoError(t, os.Symlink("python3.10", filepath.Join(usedDir, "bin", "python")))

	caches.RepairSharedCaches(t.Context())

	assert.NoDirExists(t, cpBroken, "broken corepack install must be removed whole")
	assert.DirExists(t, cpHealthy)
	assert.DirExists(t, cpArray, "unknown/array bin corepack layout must be left alone")
	assert.DirExists(t, cpNoMarker, "corepack dir without marker must be left alone")
	assert.DirExists(t, cpTemp, "in-progress corepack download must be left alone")

	assert.NoDirExists(t, pyBroken, "broken uv-python install must be removed whole")
	assert.DirExists(t, pyHealthy)
	assert.DirExists(t, pyTemp, "in-progress uv-python .temp must be left alone")
	assert.DirExists(t, pyUnknown, "unknown uv-python layout must be left alone")
	assert.DirExists(t, usedDir, "in-use uv-python dir must be left alone")

	// Exactly two repair log lines (one for corepack, one for uv-python).
	logText := logs.String()
	assert.Equal(t, 2, strings.Count(logText, "node.cache_repaired"),
		"expected one log line per repair, got:\n%s", logText)
	assert.Contains(t, logText, "cache=corepack")
	assert.Contains(t, logText, "cache=uv-python")
}

func TestTrimSharedCachesAllOtherTrees(t *testing.T) {
	now := time.Now()
	old := now.Add(-5 * time.Hour)
	epoch := time.Date(1985, time.October, 26, 8, 15, 0, 0, time.UTC)

	nodeHome, caches, _ := setupSharedCacheTest(t, func([]string) (map[string]bool, bool) { return nil, true })

	// uv-python: fresh BUILD with 1985 inner file survives; old BUILD goes whole; .temp untouched.
	pyFresh := filepath.Join(SharedCacheDir(nodeHome, "uv-python"), "cpython-3.12.16-fresh")
	writeFileAt(t, filepath.Join(pyFresh, "bin", "python3.12"), "elf", epoch)
	writeFileAt(t, filepath.Join(pyFresh, "BUILD"), "20260101", now)
	pyOld := filepath.Join(SharedCacheDir(nodeHome, "uv-python"), "cpython-3.11.0-old")
	writeFileAt(t, filepath.Join(pyOld, "bin", "python3.11"), "elf", epoch)
	writeFileAt(t, filepath.Join(pyOld, "BUILD"), "20250101", old)
	pyTemp := filepath.Join(SharedCacheDir(nodeHome, "uv-python"), ".temp", "dl")
	writeFileAt(t, filepath.Join(pyTemp, "part"), "x", old)

	// ms-playwright: fresh INSTALLATION_COMPLETE with 1985 inner file survives; old goes whole; .links untouched.
	pwFresh := filepath.Join(SharedCacheDir(nodeHome, "ms-playwright"), "chromium-1208")
	writeFileAt(t, filepath.Join(pwFresh, "chrome"), "bin", epoch)
	writeFileAt(t, filepath.Join(pwFresh, "INSTALLATION_COMPLETE"), "", now)
	pwOld := filepath.Join(SharedCacheDir(nodeHome, "ms-playwright"), "firefox-1100")
	writeFileAt(t, filepath.Join(pwOld, "firefox"), "bin", epoch)
	writeFileAt(t, filepath.Join(pwOld, "INSTALLATION_COMPLETE"), "", old)
	pwLink := filepath.Join(SharedCacheDir(nodeHome, "ms-playwright"), ".links", "abc")
	writeFileAt(t, pwLink, "/some/pkg", old)

	// rustup: toolchains/<name> aged by manifest; downloads/ single-file; settings.toml untouched.
	ruFresh := filepath.Join(SharedCacheDir(nodeHome, "rustup"), "toolchains", "stable-fresh")
	writeFileAt(t, filepath.Join(ruFresh, "bin", "rustc"), "bin", epoch)
	writeFileAt(t, filepath.Join(ruFresh, "lib", "rustlib", "multirust-channel-manifest.toml"), "m", now)
	ruOld := filepath.Join(SharedCacheDir(nodeHome, "rustup"), "toolchains", "stable-old")
	writeFileAt(t, filepath.Join(ruOld, "bin", "rustc"), "bin", epoch)
	writeFileAt(t, filepath.Join(ruOld, "lib", "rustlib", "multirust-channel-manifest.toml"), "m", old)
	ruDL := filepath.Join(SharedCacheDir(nodeHome, "rustup"), "downloads", "old.tar.xz")
	writeFileAt(t, ruDL, "tar", old)
	ruSettings := filepath.Join(SharedCacheDir(nodeHome, "rustup"), "settings.toml")
	writeFileAt(t, ruSettings, "version = '12'", old)

	// cargo: registry/src & git/checkouts aged by .cargo-ok; git/db aged by FETCH_HEAD; registry/cache single-file; bin untouched.
	cgSrcFresh := filepath.Join(SharedCacheDir(nodeHome, "cargo"), "registry", "src", "idx-1", "serde-1.0.0")
	writeFileAt(t, filepath.Join(cgSrcFresh, "src", "lib.rs"), "fn f(){}", epoch)
	writeFileAt(t, filepath.Join(cgSrcFresh, ".cargo-ok"), `{"v":1}`, now)
	cgSrcOld := filepath.Join(SharedCacheDir(nodeHome, "cargo"), "registry", "src", "idx-1", "old-0.1.0")
	writeFileAt(t, filepath.Join(cgSrcOld, "src", "lib.rs"), "fn f(){}", epoch)
	writeFileAt(t, filepath.Join(cgSrcOld, ".cargo-ok"), `{"v":1}`, old)
	cgGitOld := filepath.Join(SharedCacheDir(nodeHome, "cargo"), "git", "checkouts", "repo-1", "abc123")
	writeFileAt(t, filepath.Join(cgGitOld, "Cargo.toml"), "", epoch)
	writeFileAt(t, filepath.Join(cgGitOld, ".cargo-ok"), `{"v":1}`, old)
	cgCache := filepath.Join(SharedCacheDir(nodeHome, "cargo"), "registry", "cache", "idx-1", "old.crate")
	writeFileAt(t, cgCache, "tar", old)
	cgBin := filepath.Join(SharedCacheDir(nodeHome, "cargo"), "bin", "cargo-nextest")
	writeFileAt(t, cgBin, "bin", old)

	// uv: archive-v0, environments-v2, builds-v0, git-v2/checkouts (+ .ok), wheels-v8 single-file.
	uvArchOld := filepath.Join(SharedCacheDir(nodeHome, "uv"), "archive-v0", "arch1")
	writeFileAt(t, filepath.Join(uvArchOld, "pkg", "mod.py"), "x", epoch)
	require.NoError(t, os.Chtimes(uvArchOld, old, old))
	uvEnvFresh := filepath.Join(SharedCacheDir(nodeHome, "uv"), "environments-v2", "env-fresh")
	writeFileAt(t, filepath.Join(uvEnvFresh, "lib", "mod.py"), "x", epoch)
	writeFileAt(t, filepath.Join(uvEnvFresh, "pyvenv.cfg"), "home = /usr", now)
	uvBuildOld := filepath.Join(SharedCacheDir(nodeHome, "uv"), "builds-v0", "tmp1")
	writeFileAt(t, filepath.Join(uvBuildOld, "build.py"), "x", epoch)
	require.NoError(t, os.Chtimes(uvBuildOld, old, old))
	uvGitOld := filepath.Join(SharedCacheDir(nodeHome, "uv"), "git-v2", "checkouts", "r1", "rev1")
	writeFileAt(t, filepath.Join(uvGitOld, "setup.py"), "x", epoch)
	uvGitOldOK := uvGitOld + ".ok"
	writeFileAt(t, uvGitOldOK, "", old)
	uvWheel := filepath.Join(SharedCacheDir(nodeHome, "uv"), "wheels-v8", "pypi", "foo.whl")
	writeFileAt(t, uvWheel, "whl", old)

	// npm: _npx/<hash> whole unit (locked one skipped); _cacache single-file.
	npxFresh := filepath.Join(SharedCacheDir(nodeHome, "npm"), "_npx", "1111111111111111")
	writeFileAt(t, filepath.Join(npxFresh, "node_modules", "pkg", "index.js"), "x", epoch)
	writeFileAt(t, filepath.Join(npxFresh, "package-lock.json"), "{}", now)
	npxOld := filepath.Join(SharedCacheDir(nodeHome, "npm"), "_npx", "2222222222222222")
	writeFileAt(t, filepath.Join(npxOld, "node_modules", "pkg", "index.js"), "x", epoch)
	writeFileAt(t, filepath.Join(npxOld, "package-lock.json"), "{}", old)
	npxLocked := filepath.Join(SharedCacheDir(nodeHome, "npm"), "_npx", "3333333333333333")
	writeFileAt(t, filepath.Join(npxLocked, "package.json"), "{}", old)
	require.NoError(t, os.MkdirAll(filepath.Join(npxLocked, "concurrency.lock"), 0o700))
	npmCacache := filepath.Join(SharedCacheDir(nodeHome, "npm"), "_cacache", "content-v2", "sha512", "ab", "cd", "blob")
	writeFileAt(t, npmCacache, "blob", old)

	// xdg: pnpm/dlx/<hash> whole unit; other xdg files single-file.
	dlxFresh := filepath.Join(SharedCacheDir(nodeHome, "xdg"), "pnpm", "dlx", "aaaa")
	writeFileAt(t, filepath.Join(dlxFresh, "prep1", "node_modules", "a", "index.js"), "x", epoch)
	writeFileAt(t, filepath.Join(dlxFresh, "prep1", "pnpm-lock.yaml"), "lockfileVersion: 9", now)
	require.NoError(t, os.Symlink("prep1", filepath.Join(dlxFresh, "pkg")))
	dlxOld := filepath.Join(SharedCacheDir(nodeHome, "xdg"), "pnpm", "dlx", "bbbb")
	writeFileAt(t, filepath.Join(dlxOld, "prep2", "node_modules", "b", "index.js"), "x", epoch)
	writeFileAt(t, filepath.Join(dlxOld, "prep2", "pnpm-lock.yaml"), "lockfileVersion: 9", old)
	require.NoError(t, os.Chtimes(dlxOld, old, old))
	xdgOther := filepath.Join(SharedCacheDir(nodeHome, "xdg"), "gh", "old-cache")
	writeFileAt(t, xdgOther, "resp", old)

	// pip & ccache: single-file.
	pipFile := filepath.Join(SharedCacheDir(nodeHome, "pip"), "http-v2", "entry")
	writeFileAt(t, pipFile, "http", old)
	ccFile := filepath.Join(SharedCacheDir(nodeHome, "ccache"), "a", "b", "obj.R")
	writeFileAt(t, ccFile, "obj", old)

	// Guard: symlink inside cache pointing outside must never be followed.
	outside := filepath.Join(filepath.Dir(nodeHome), "outside-secret")
	writeFileAt(t, filepath.Join(outside, "keep.txt"), "precious", old)
	require.NoError(t, os.Symlink(outside, filepath.Join(SharedCacheDir(nodeHome, "pip"), "escaped")))
	require.NoError(t, os.Symlink(outside, filepath.Join(SharedCacheDir(nodeHome, "uv-python"), "linked-python")))

	_ = caches.Trim(t.Context(), func(fn func()) { fn() })

	// uv-python
	assert.FileExists(t, filepath.Join(pyFresh, "bin", "python3.12"))
	assert.NoDirExists(t, pyOld)
	assert.FileExists(t, filepath.Join(pyTemp, "part"))

	// ms-playwright
	assert.FileExists(t, filepath.Join(pwFresh, "chrome"))
	assert.NoDirExists(t, pwOld)
	assert.FileExists(t, pwLink)

	// rustup
	assert.FileExists(t, filepath.Join(ruFresh, "bin", "rustc"))
	assert.NoDirExists(t, ruOld)
	assert.NoFileExists(t, ruDL)
	assert.FileExists(t, ruSettings)

	// cargo
	assert.FileExists(t, filepath.Join(cgSrcFresh, "src", "lib.rs"))
	assert.NoDirExists(t, cgSrcOld)
	assert.NoDirExists(t, cgGitOld)
	assert.NoFileExists(t, cgCache)
	assert.FileExists(t, cgBin)

	// uv
	assert.NoDirExists(t, uvArchOld)
	assert.FileExists(t, filepath.Join(uvEnvFresh, "lib", "mod.py"))
	assert.NoDirExists(t, uvBuildOld)
	assert.NoDirExists(t, uvGitOld)
	assert.NoFileExists(t, uvGitOldOK)
	assert.NoFileExists(t, uvWheel)

	// npm
	assert.FileExists(t, filepath.Join(npxFresh, "node_modules", "pkg", "index.js"))
	assert.NoDirExists(t, npxOld)
	assert.DirExists(t, npxLocked)
	assert.NoFileExists(t, npmCacache)

	// xdg
	assert.FileExists(t, filepath.Join(dlxFresh, "prep1", "node_modules", "a", "index.js"))
	assert.NoDirExists(t, dlxOld)
	assert.NoFileExists(t, xdgOther)

	// pip & ccache
	assert.NoFileExists(t, pipFile)
	assert.NoFileExists(t, ccFile)

	// Symlink guard
	assert.FileExists(t, filepath.Join(outside, "keep.txt"))
}

// Corepack writes a list of command names, not a map, for an install that is one JavaScript file, and takes the
// file's name from the download URL (corepackUtils.ts:421-428): Yarn Berry's own, or a package manager named by URL.
func TestRepairSharedCachesCorepackSingleFileInstalls(t *testing.T) {
	nodeHome, caches, logs := setupSharedCacheTest(t, func([]string) (map[string]bool, bool) { return nil, true })
	v1 := filepath.Join(SharedCacheDir(nodeHome, "corepack"), "v1")
	const yarnMarker = `{"locator":{"name":"yarn","reference":"%s"},"bin":["yarn","yarnpkg"],"hash":"sha512.00"}`
	const urlMarker = `{"locator":{"name":"yarn","reference":"https://example.test/dl/custom.js#sha1.00"},"bin":["yarn"]}`
	const urlDir = "https%3A%2F%2Fexample.test%2Fdl%2F"

	broken := filepath.Join(v1, "yarn", "4.6.0")
	writeFileAt(t, filepath.Join(broken, ".corepack"), fmt.Sprintf(yarnMarker, "4.6.0"), time.Now())
	healthy := filepath.Join(v1, "yarn", "4.5.0")
	writeFileAt(t, filepath.Join(healthy, ".corepack"), fmt.Sprintf(yarnMarker, "4.5.0"), time.Now())
	writeFileAt(t, filepath.Join(healthy, "yarn.js"), "ok", time.Now())
	urlBroken := filepath.Join(v1, "yarn", urlDir+"custom.js")
	writeFileAt(t, filepath.Join(urlBroken, ".corepack"), urlMarker, time.Now())
	urlHealthy := filepath.Join(v1, "yarn", urlDir+"healthy.js")
	writeFileAt(t, filepath.Join(urlHealthy, ".corepack"), urlMarker, time.Now())
	writeFileAt(t, filepath.Join(urlHealthy, "custom.js"), "ok", time.Now())

	caches.RepairSharedCaches(t.Context())

	assert.NoDirExists(t, broken)
	assert.FileExists(t, filepath.Join(healthy, "yarn.js"))
	assert.NoDirExists(t, urlBroken)
	assert.FileExists(t, filepath.Join(urlHealthy, "custom.js"))
	assert.Equal(t, 2, strings.Count(logs.String(), "node.cache_repaired"), "logs:\n%s", logs.String())
}

// Installs that lie deeper in a cache, or in one nothing here knows, are never trimmed file by file: the oldest file
// of each tree would go first and leave a tree its tool still takes for complete.
func TestTrimSharedCachesNestedInstallTrees(t *testing.T) {
	now := time.Now()
	old := now.Add(-5 * time.Hour)
	epoch := time.Date(1985, time.October, 26, 8, 15, 0, 0, time.UTC)
	nodeHome, caches, _ := setupSharedCacheTest(t, func([]string) (map[string]bool, bool) { return nil, true })
	xdg, uv := SharedCacheDir(nodeHome, "xdg"), SharedCacheDir(nodeHome, "uv")
	ageTree := func(root string) {
		var dirs []string
		require.NoError(t, filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				dirs = append(dirs, path)
			}
			return err
		}))
		for _, dir := range dirs {
			require.NoError(t, os.Chtimes(dir, old, old))
		}
	}

	// virtualenv 21.18.1: wheel/<python>/image/1/<installer>/<sha256>, built read-only; it reuses any that has content.
	images := filepath.Join(xdg, "virtualenv", "wheel", "3.12", "image", "1")
	imageOld := filepath.Join(images, "CopyPipInstall", "aaaa")
	writeFileAt(t, filepath.Join(imageOld, "pip", "__main__.py"), "x", old)
	imageLock := filepath.Join(images, "CopyPipInstall", "aaaa.lock")
	writeFileAt(t, imageLock, "", old)
	staging := filepath.Join(images, "CopyPipInstall-cccc", "pip", "__main__.py")
	writeFileAt(t, staging, "x", old)
	wheel := filepath.Join(xdg, "virtualenv", "wheel", "house", "pypi", "pip.whl")
	writeFileAt(t, wheel, "whl", old)
	ageTree(filepath.Join(xdg, "virtualenv"))
	require.NoError(t, os.Chmod(filepath.Join(imageOld, "pip"), 0o500)) //nolint:gosec // as virtualenv leaves it
	require.NoError(t, os.Chmod(imageOld, 0o500))                       //nolint:gosec // as virtualenv leaves it
	t.Cleanup(func() {
		for _, dir := range []string{imageOld, filepath.Join(imageOld, "pip")} {
			_ = os.Chmod(dir, 0o700) //nolint:gosec // so the test's directory can be removed
		}
	})
	imageFresh := filepath.Join(xdg, "virtualenv", "wheel", "3.13", "image", "1", "CopyPipInstall", "bbbb")
	writeFileAt(t, filepath.Join(imageFresh, "pip", "__main__.py"), "x", epoch)
	require.NoError(t, os.Mkdir(filepath.Join(imageFresh, "empty"), 0o700))
	imageTrash := filepath.Join(filepath.Dir(imageFresh), sharedCacheTrashPrefix+"rm_1")
	writeFileAt(t, filepath.Join(imageTrash, "pip"), "x", now)

	// uv: sdists-v*/<index>/<package>/<version>/<revision>/src counts as unpacked while the directory is there.
	sdistOld := filepath.Join(uv, "sdists-v11", "pypi", "a", "1.0", "rev1")
	writeFileAt(t, filepath.Join(sdistOld, "src", "setup.py"), "x", epoch)
	writeFileAt(t, filepath.Join(sdistOld, "metadata.msgpack"), "x", old)
	ageTree(filepath.Join(uv, "sdists-v11"))
	sdistFresh := filepath.Join(uv, "sdists-v11", "pypi", "b", "1.0", "rev2")
	writeFileAt(t, filepath.Join(sdistFresh, "src", "setup.py"), "x", epoch)
	require.NoError(t, os.Chtimes(filepath.Join(sdistFresh, "src"), epoch, epoch))

	// An unknown application's cache under xdg goes whole, by the newest thing in it.
	appOld := filepath.Join(xdg, "some-app")
	writeFileAt(t, filepath.Join(appOld, "pkg", "index.js"), "x", epoch)
	ageTree(appOld)
	appFresh := filepath.Join(xdg, ".bun")
	writeFileAt(t, filepath.Join(appFresh, "install", "cache", "left-pad@1.3.0", "index.js"), "x", epoch)

	_ = caches.Trim(t.Context(), func(fn func()) { fn() })

	assert.NoDirExists(t, imageOld)
	assert.FileExists(t, imageLock, "a lock another process may hold must stay")
	assert.FileExists(t, staging, "an image being built must be left alone")
	assert.NoFileExists(t, wheel)
	assert.FileExists(t, filepath.Join(imageFresh, "pip", "__main__.py"))
	assert.DirExists(t, filepath.Join(imageFresh, "empty"), "a kept tree must keep its empty directories")
	assert.NoDirExists(t, imageTrash)
	assert.NoDirExists(t, filepath.Join(sdistOld, "src"))
	assert.NoFileExists(t, filepath.Join(sdistOld, "metadata.msgpack"))
	assert.FileExists(t, filepath.Join(sdistFresh, "src", "setup.py"))
	assert.NoDirExists(t, appOld)
	assert.FileExists(t, filepath.Join(appFresh, "install", "cache", "left-pad@1.3.0", "index.js"))
}
