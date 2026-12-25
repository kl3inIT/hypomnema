package diskguard

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

const (
	// sharedCacheTrashPrefix marks an install unit renamed aside on the same volume before recursive removal, so
	// readers never see a half-deleted directory and a crash between rename and removal can be swept on next start
	// or trim (issue #2961).
	sharedCacheTrashPrefix = ".hypomnema-trash-"
	// maxCorepackMarkerBytes caps reading .corepack JSON so an unexpected file cannot consume unbounded memory.
	maxCorepackMarkerBytes = 64 << 10
	// maxSymlinkHops bounds relative symlink resolution inside a uv-python install tree during repair.
	maxSymlinkHops = 4
)

// regenerableSharedCaches are the node-shared caches under <nodeHome>/cache that do not have a
// specialized trimmer (unlike go-build, golangci-lint, and pnpm-store). Caches whose single files
// are safe to lose (pip, ccache, npm/_cacache, cargo/registry/cache, rustup/downloads, flat uv caches
// and those of singleFileXDGCaches) are evicted oldest-first by file mtime; install trees (corepack,
// uv-python, ms-playwright, rustup/toolchains, cargo unpacked sources/git, uv
// archives/envs/builds/git/bins/unpacked sdists, npm/_npx, xdg/pnpm/dlx, xdg/virtualenv images) and
// every other xdg cache go whole via rename-aside or stay, aged by install/use metadata rather than
// inner archive mtimes (issue #2961). go-mod is intentionally excluded and kept protected.
var regenerableSharedCaches = []string{
	"uv",
	"pip",
	"npm",
	"ccache",
	"xdg",
	"corepack",
	"cargo",
	"rustup",
	"uv-python",
	"ms-playwright",
}

// singleFileXDGCaches are the caches under xdg known to hold only files that stand alone: gh's API responses and
// run logs, fontconfig's index of each font directory, and Claude Code's MCP logs. An application not named here
// may keep installs, as bun does in .bun/install/cache, so its cache goes whole (issue #2961).
var singleFileXDGCaches = []string{"gh", "fontconfig", "claude-cli-nodejs"}

type treeAction int

const (
	trimFiles treeAction = iota
	trimWhole
	leaveAlone
)

// treeRule says what to do with the entry at rel, its path from the cache's root, while a cache is walked. Files are
// asked about too, and trimWhole counts for directories only.
type treeRule func(rel []string) treeAction

// virtualenvRule keeps whole the images virtualenv installs seed packages from, xdg/virtualenv/wheel/<python>/image/
// <format>/<installer>/<image>: it reuses any image that has content (pypa/virtualenv@21.18.1
// seed/embed/via_app_data/pip_install/base.py:354-368). The locks beside the images, and the <installer>-<image>
// directory one is built in (base.py:261-282), are left to virtualenv.
func virtualenvRule(rel []string) treeAction {
	// virtualenv, wheel, <python>, image, <format>, <installer>, <image>
	if len(rel) < 6 || rel[1] != "wheel" || rel[3] != "image" {
		return trimFiles
	}
	if len(rel) == 6 {
		if strings.Contains(rel[5], "-") {
			return leaveAlone
		}
		return trimFiles
	}
	if strings.HasSuffix(rel[6], ".lock") {
		return leaveAlone
	}
	return trimWhole
}

// uvSdistRule keeps whole a source distribution uv unpacked, sdists-v*/.../<revision>/src: uv takes it for complete
// while the directory exists (astral-sh/uv@26bb5c7 crates/uv-distribution/src/source/mod.rs:225,720).
func uvSdistRule(rel []string) treeAction {
	if rel[len(rel)-1] == "src" {
		return trimWhole
	}
	return trimFiles
}

type sharedCacheHandle struct {
	name      string
	path      string
	root      *os.Root
	mount     mountID
	protected []os.FileInfo
}

type sharedCacheEntry struct {
	cache        *sharedCacheHandle
	rel          []string
	info         fs.FileInfo
	age          time.Time
	isUnit       bool
	fullPath     string
	siblingFiles []string
	// byNewest says that age is the newest mtime in the unit's whole tree, which a write since the scan changes.
	byNewest bool
}

// RepairSharedCaches sweeps any leftover rename-aside trash directories from an interrupted removal and removes
// provably incomplete installs in shared caches (corepack and uv-python) so their tools reinstall cleanly.
// Safe to call at node start and before a trim; never follows symlinks, crosses mounts, or touches go-mod.
func (c Caches) RepairSharedCaches(ctx context.Context) {
	if ctx.Err() != nil || c.NodeHome == "" || !filepath.IsAbs(c.NodeHome) {
		return
	}
	volumePath := c.worktreeVolume()
	if !RealDir(volumePath) {
		return
	}
	var protected []string
	if sharedMod := SharedCacheDir(c.NodeHome, "go-mod"); sharedMod != "" {
		protected = append(protected, sharedMod)
	}
	c.repairSharedCaches(WithProtection(ctx, protected...), volumePath)
}

func (c Caches) repairSharedCaches(ctx context.Context, worktreeVolume string) {
	expectedMount, err := volume(worktreeVolume)
	if err != nil {
		return
	}
	handles := c.openSharedCaches(ctx, worktreeVolume, expectedMount)
	defer closeSharedCaches(handles)

	for _, h := range handles {
		if ctx.Err() != nil {
			return
		}
		c.sweepTrashedUnits(ctx, h)
		switch h.name {
		case "corepack":
			c.repairCorepack(ctx, h)
		case "uv-python":
			c.repairUVPython(ctx, h)
		}
	}
}

func (c Caches) openSharedCaches(
	ctx context.Context, worktreeVolume string, expectedMount mountID,
) []*sharedCacheHandle {
	var handles []*sharedCacheHandle
	for _, name := range regenerableSharedCaches {
		if ctx.Err() != nil {
			break
		}
		dir := SharedCacheDir(c.NodeHome, name)
		if dir == "" || !RealDir(dir) || !SameVolume(worktreeVolume, dir) {
			continue
		}
		protected, err := deletionIdentities(ctx, dir, c.NodeHome, dir, false)
		if err != nil {
			if c.Logger != nil {
				c.Logger.WarnContext(ctx, "could not inspect shared cache for trimming",
					slog.String("path", dir), slog.Any("error", err))
			}
			continue
		}
		root, err := OpenRealDir(dir)
		if err != nil {
			if c.Logger != nil {
				c.Logger.WarnContext(ctx, "could not open shared cache for trimming",
					slog.String("path", dir), slog.Any("error", err))
			}
			continue
		}
		mount, err := volumeAt(root, ".")
		if err != nil || mount != expectedMount {
			_ = root.Close()
			continue
		}
		handles = append(handles, &sharedCacheHandle{
			name:      name,
			path:      dir,
			root:      root,
			mount:     mount,
			protected: protected,
		})
	}
	return handles
}

func closeSharedCaches(handles []*sharedCacheHandle) {
	for _, h := range handles {
		_ = h.root.Close()
	}
}

// trimSharedCaches performs mtime-sorted LRU eviction across all regenerable shared caches under
// <nodeHome>/cache (excluding go-mod, go-build, golangci-lint, and pnpm-store) until needsRoom
// becomes false, always skipping entries newer than mtimeInterval (1h). Install trees are evicted
// whole via atomic rename-aside on the same volume, aged by install/use metadata rather than inner
// archive mtimes, and never evicted while in use by a running process (issue #2961).
func (c Caches) trimSharedCaches(ctx context.Context, worktreeVolume string, needsRoom func() bool) {
	if c.NodeHome == "" || !filepath.IsAbs(c.NodeHome) || !needsRoom() {
		return
	}
	expectedMount, err := volume(worktreeVolume)
	if err != nil {
		return
	}

	// Clean any crashed rename-aside trash and repair provably broken installs before evicting.
	c.repairSharedCaches(ctx, worktreeVolume)
	if !needsRoom() {
		return
	}

	handles := c.openSharedCaches(ctx, worktreeVolume, expectedMount)
	defer closeSharedCaches(handles)

	var candidates []sharedCacheEntry
	for _, h := range handles {
		if ctx.Err() != nil {
			return
		}
		candidates = scanSharedCache(ctx, h, candidates)
	}

	if len(candidates) == 0 {
		return
	}

	slices.SortFunc(candidates, func(a, b sharedCacheEntry) int {
		if d := a.age.Compare(b.age); d != 0 {
			return d
		}
		if d := cmp.Compare(a.cache.name, b.cache.name); d != 0 {
			return d
		}
		return cmp.Compare(strings.Join(a.rel, "/"), strings.Join(b.rel, "/"))
	})

	cutoff := time.Now().Add(-mtimeInterval)

	// Collect all eligible whole-unit directories so we can check process use in a single scan.
	var unitDirs []string
	for _, entry := range candidates {
		if !entry.age.Before(cutoff) {
			break
		}
		if entry.isUnit {
			unitDirs = append(unitDirs, entry.fullPath)
		}
	}
	var (
		inUse map[string]bool
		known bool
	)
	if len(unitDirs) > 0 && c.InUse != nil {
		inUse, known = c.InUse(unitDirs)
	}

	for _, entry := range candidates {
		if ctx.Err() != nil || !needsRoom() {
			break
		}
		if !entry.age.Before(cutoff) {
			break
		}
		if entry.isUnit {
			if !known || inUse[entry.fullPath] {
				continue
			}
			if _, err := c.removeSharedCacheUnit(ctx, entry, true); err != nil && !os.IsNotExist(err) {
				if c.Logger != nil {
					c.Logger.WarnContext(ctx, "could not remove shared cache unit",
						slog.String("cache", entry.cache.name),
						slog.String("unit", strings.Join(entry.rel, "/")),
						slog.Any("error", err))
				}
			}
			continue
		}
		if err := removeSharedCacheEntry(ctx, entry); err != nil && !os.IsNotExist(err) {
			if c.Logger != nil {
				c.Logger.WarnContext(ctx, "could not remove shared cache entry",
					slog.String("cache", entry.cache.name), slog.Any("error", err))
			}
		}
	}
}

// scanSharedCache dispatches each cache to its unit-aware or single-file scanner.
func scanSharedCache(ctx context.Context, h *sharedCacheHandle, candidates []sharedCacheEntry) []sharedCacheEntry {
	switch h.name {
	case "corepack":
		return scanCorepack(ctx, h, candidates)
	case "uv-python":
		return scanUVPython(ctx, h, candidates)
	case "ms-playwright":
		return scanPlaywright(ctx, h, candidates)
	case "rustup":
		return scanRustup(ctx, h, candidates)
	case "cargo":
		return scanCargo(ctx, h, candidates)
	case "uv":
		return scanUV(ctx, h, candidates)
	case "npm":
		return scanNPM(ctx, h, candidates)
	case "xdg":
		return scanXDG(ctx, h, candidates)
	default:
		// pip, ccache: single files are safe to evict individually.
		return scanSharedCacheDir(ctx, h, h.root, nil, candidates)
	}
}

// scanCorepack scans corepack/v1/<tool>/<version> units, aged by .corepack marker mtime.
// In-progress downloads (v1/corepack-<pid>-<hex>) and directories without .corepack are skipped.
func scanCorepack(ctx context.Context, h *sharedCacheHandle, candidates []sharedCacheEntry) []sharedCacheEntry {
	v1, err := openCheckedChild(h, h.root, "v1")
	if err != nil {
		return candidates
	}
	defer v1.Close() //nolint:errcheck // directory handle

	tools, err := fs.ReadDir(v1.FS(), ".")
	if err != nil {
		return candidates
	}
	for _, tool := range tools {
		if ctx.Err() != nil {
			return candidates
		}
		tName := tool.Name()
		if !tool.IsDir() || tool.Type()&os.ModeSymlink != 0 ||
			strings.HasPrefix(tName, ".") || strings.HasPrefix(tName, "corepack-") {
			continue
		}
		toolDir, err := openCheckedChild(h, v1, tName)
		if err != nil {
			continue
		}
		versions, err := fs.ReadDir(toolDir.FS(), ".")
		if err == nil {
			for _, ver := range versions {
				if ctx.Err() != nil {
					break
				}
				vName := ver.Name()
				if !ver.IsDir() || ver.Type()&os.ModeSymlink != 0 || strings.HasPrefix(vName, ".") {
					continue
				}
				info, err := toolDir.Lstat(vName)
				if err != nil || !info.IsDir() || sameIdentity(info, h.protected) || checkMountAt(toolDir, vName, h.mount) != nil {
					continue
				}
				verRoot, err := openCheckedChild(h, toolDir, vName)
				if err != nil {
					continue
				}
				markerInfo, mErr := verRoot.Lstat(".corepack")
				_ = verRoot.Close()
				if mErr != nil || !markerInfo.Mode().IsRegular() {
					continue
				}
				rel := []string{"v1", tName, vName}
				candidates = append(candidates, sharedCacheEntry{
					cache:    h,
					rel:      rel,
					info:     info,
					age:      markerInfo.ModTime(),
					isUnit:   true,
					fullPath: filepath.Join(h.path, "v1", tName, vName),
				})
			}
		}
		_ = toolDir.Close()
	}
	return candidates
}

// scanUVPython scans top-level uv-python/<key> install units, aged by BUILD file or unit dir mtime.
// Dot-prefixed entries (.temp, .lock, .gitignore) and minor-version symlinks are skipped.
func scanUVPython(ctx context.Context, h *sharedCacheHandle, candidates []sharedCacheEntry) []sharedCacheEntry {
	return scanUnitChildren(ctx, h, h.root, nil, []string{"BUILD"}, nil, nil, candidates)
}

// scanPlaywright scans top-level ms-playwright/<browser>-<rev> install units, aged by INSTALLATION_COMPLETE
// or unit dir mtime. Dot-prefixed (.links) and double-underscore (__dirlock) entries are skipped.
func scanPlaywright(ctx context.Context, h *sharedCacheHandle, candidates []sharedCacheEntry) []sharedCacheEntry {
	skip := func(name string) bool {
		return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "__")
	}
	return scanUnitChildren(ctx, h, h.root, nil, []string{"INSTALLATION_COMPLETE"}, nil, skip, candidates)
}

// scanRustup scans rustup/toolchains/<name> as whole units (aged by multirust manifest/config) and
// rustup/downloads as single-file LRU. settings.toml, tmp/, and update-hashes/ are left untouched.
func scanRustup(ctx context.Context, h *sharedCacheHandle, candidates []sharedCacheEntry) []sharedCacheEntry {
	if tc, err := openCheckedChild(h, h.root, "toolchains"); err == nil {
		candidates = scanUnitChildren(ctx, h, tc, []string{"toolchains"}, []string{
			filepath.Join("lib", "rustlib", "multirust-channel-manifest.toml"),
			filepath.Join("lib", "rustlib", "multirust-config.toml"),
		}, nil, nil, candidates)
		_ = tc.Close()
	}
	if dl, err := openCheckedChild(h, h.root, "downloads"); err == nil {
		candidates = scanSharedCacheDir(ctx, h, dl, []string{"downloads"}, candidates)
		_ = dl.Close()
	}
	return candidates
}

// scanCargo scans cargo/registry/src/<idx>/<pkg>-<ver>, cargo/git/checkouts/<repo>/<rev>, and
// cargo/git/db/<repo> as whole units, and cargo/registry/cache + cargo/registry/index as single-file LRU.
// cargo/bin and root metadata/lock files are left untouched.
func scanCargo(ctx context.Context, h *sharedCacheHandle, candidates []sharedCacheEntry) []sharedCacheEntry {
	if reg, err := openCheckedChild(h, h.root, "registry"); err == nil {
		if cacheDir, err := openCheckedChild(h, reg, "cache"); err == nil {
			candidates = scanSharedCacheDir(ctx, h, cacheDir, []string{"registry", "cache"}, candidates)
			_ = cacheDir.Close()
		}
		if idxDir, err := openCheckedChild(h, reg, "index"); err == nil {
			candidates = scanSharedCacheDir(ctx, h, idxDir, []string{"registry", "index"}, candidates)
			_ = idxDir.Close()
		}
		if srcDir, err := openCheckedChild(h, reg, "src"); err == nil {
			candidates = scanNestedUnitChildren(ctx, h, srcDir, []string{"registry", "src"}, []string{".cargo-ok"}, candidates)
			_ = srcDir.Close()
		}
		_ = reg.Close()
	}
	if gitDir, err := openCheckedChild(h, h.root, "git"); err == nil {
		if checkouts, err := openCheckedChild(h, gitDir, "checkouts"); err == nil {
			candidates = scanNestedUnitChildren(
				ctx, h, checkouts, []string{"git", "checkouts"}, []string{".cargo-ok"}, candidates,
			)
			_ = checkouts.Close()
		}
		if dbDir, err := openCheckedChild(h, gitDir, "db"); err == nil {
			candidates = scanUnitChildren(
				ctx, h, dbDir, []string{"git", "db"}, []string{"FETCH_HEAD", "HEAD"}, nil, nil, candidates,
			)
			_ = dbDir.Close()
		}
		_ = gitDir.Close()
	}
	return candidates
}

// scanUV scans uv's install/checkout buckets (archive-v0, environments-v2, builds-v0, git-v2, binaries-v0)
// and unpacked source distributions (sdists-v*, uvSdistRule) as whole units and the remaining metadata/wheel/content-addressed buckets as single-file LRU.
func scanUV(ctx context.Context, h *sharedCacheHandle, candidates []sharedCacheEntry) []sharedCacheEntry {
	entries, err := fs.ReadDir(h.root.FS(), ".")
	if err != nil {
		return candidates
	}
	for _, entry := range entries {
		if ctx.Err() != nil {
			return candidates
		}
		name := entry.Name()
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || strings.HasPrefix(name, ".") {
			continue
		}
		sub, err := openCheckedChild(h, h.root, name)
		if err != nil {
			continue
		}
		switch {
		case strings.HasPrefix(name, "archive-v"):
			candidates = scanUnitChildren(ctx, h, sub, []string{name}, nil, nil, nil, candidates)
		case strings.HasPrefix(name, "environments-v"):
			candidates = scanUnitChildren(ctx, h, sub, []string{name}, []string{"pyvenv.cfg"}, nil, nil, candidates)
		case strings.HasPrefix(name, "builds-v"):
			candidates = scanUnitChildren(ctx, h, sub, []string{name}, nil, nil, nil, candidates)
		case strings.HasPrefix(name, "binaries-v"):
			candidates = scanNestedUnitChildren(ctx, h, sub, []string{name}, nil, candidates)
		case strings.HasPrefix(name, "git-v"):
			if checkouts, err := openCheckedChild(h, sub, "checkouts"); err == nil {
				candidates = scanUVGitCheckouts(ctx, h, checkouts, []string{name, "checkouts"}, candidates)
				_ = checkouts.Close()
			}
			if dbDir, err := openCheckedChild(h, sub, "db"); err == nil {
				candidates = scanUnitChildren(
					ctx, h, dbDir, []string{name, "db"}, []string{"FETCH_HEAD", "HEAD"}, nil, nil, candidates,
				)
				_ = dbDir.Close()
			}
		case strings.HasPrefix(name, "sdists-v"):
			candidates = scanSharedCacheTree(ctx, h, sub, []string{name}, uvSdistRule, candidates)
		default:
			candidates = scanSharedCacheDir(ctx, h, sub, []string{name}, candidates)
		}
		_ = sub.Close()
	}
	return candidates
}

// scanUVGitCheckouts scans uv/git-v*/checkouts/<repo>/<rev> units, aged by their sibling <rev>.ok marker
// (uv/crates/uv-git/src/git.rs:476,553) and removing <rev>.ok alongside the unit.
func scanUVGitCheckouts(ctx context.Context, h *sharedCacheHandle, checkouts *os.Root, prefix []string,
	candidates []sharedCacheEntry,
) []sharedCacheEntry {
	repos, err := fs.ReadDir(checkouts.FS(), ".")
	if err != nil {
		return candidates
	}
	for _, repo := range repos {
		if ctx.Err() != nil {
			return candidates
		}
		rName := repo.Name()
		if !repo.IsDir() || repo.Type()&os.ModeSymlink != 0 || strings.HasPrefix(rName, ".") {
			continue
		}
		repoDir, err := openCheckedChild(h, checkouts, rName)
		if err != nil {
			continue
		}
		revs, err := fs.ReadDir(repoDir.FS(), ".")
		if err == nil {
			for _, rev := range revs {
				if ctx.Err() != nil {
					break
				}
				vName := rev.Name()
				if !rev.IsDir() || rev.Type()&os.ModeSymlink != 0 || strings.HasPrefix(vName, ".") {
					continue
				}
				info, err := repoDir.Lstat(vName)
				if err != nil || !info.IsDir() || sameIdentity(info, h.protected) || checkMountAt(repoDir, vName, h.mount) != nil {
					continue
				}
				age := info.ModTime()
				var siblings []string
				okFile := vName + ".ok"
				if okInfo, err := repoDir.Lstat(okFile); err == nil && okInfo.Mode().IsRegular() {
					age = okInfo.ModTime()
					siblings = []string{okFile}
				}
				rel := append(slices.Clone(prefix), rName, vName)
				candidates = append(candidates, sharedCacheEntry{
					cache:        h,
					rel:          rel,
					info:         info,
					age:          age,
					isUnit:       true,
					fullPath:     filepath.Join(append([]string{h.path}, rel...)...),
					siblingFiles: siblings,
				})
			}
		}
		_ = repoDir.Close()
	}
	return candidates
}

// scanNPM scans npm/_npx/<hash> as whole units (aged by package-lock.json/package.json; skipped if
// concurrency.lock is present) and npm/_cacache + npm/_logs as single-file LRU.
func scanNPM(ctx context.Context, h *sharedCacheHandle, candidates []sharedCacheEntry) []sharedCacheEntry {
	if npx, err := openCheckedChild(h, h.root, "_npx"); err == nil {
		entries, err := fs.ReadDir(npx.FS(), ".")
		if err == nil {
			for _, entry := range entries {
				if ctx.Err() != nil {
					break
				}
				name := entry.Name()
				if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || strings.HasPrefix(name, ".") {
					continue
				}
				info, err := npx.Lstat(name)
				if err != nil || !info.IsDir() || sameIdentity(info, h.protected) || checkMountAt(npx, name, h.mount) != nil {
					continue
				}
				unitRoot, err := openCheckedChild(h, npx, name)
				if err != nil {
					continue
				}
				// libnpmexec holds concurrency.lock (dir) while installing/checking the tree.
				if _, lockErr := unitRoot.Lstat("concurrency.lock"); lockErr == nil {
					_ = unitRoot.Close()
					continue
				}
				age := markerAge(unitRoot, info.ModTime(), []string{"package-lock.json", "package.json"})
				_ = unitRoot.Close()
				rel := []string{"_npx", name}
				candidates = append(candidates, sharedCacheEntry{
					cache:    h,
					rel:      rel,
					info:     info,
					age:      age,
					isUnit:   true,
					fullPath: filepath.Join(h.path, "_npx", name),
				})
			}
		}
		_ = npx.Close()
	}
	for _, subName := range []string{"_cacache", "_logs"} {
		if sub, err := openCheckedChild(h, h.root, subName); err == nil {
			candidates = scanSharedCacheDir(ctx, h, sub, []string{subName}, candidates)
			_ = sub.Close()
		}
	}
	return candidates
}

// scanXDG scans xdg/pnpm/dlx/<hash> as whole units (aged by pkg symlink or prepare-dir lockfile/mtime,
// never inner node_modules files), xdg/virtualenv by virtualenvRule, and the rest of xdg/pnpm and
// singleFileXDGCaches as single-file LRU. Any other application's cache is one unit, aged by the newest entry in it:
// what it wrote at install or use keeps the archive mtimes beside it.
func scanXDG(ctx context.Context, h *sharedCacheHandle, candidates []sharedCacheEntry) []sharedCacheEntry {
	entries, err := fs.ReadDir(h.root.FS(), ".")
	if err != nil {
		return candidates
	}
	for _, entry := range entries {
		if ctx.Err() != nil {
			return candidates
		}
		name := entry.Name()
		if entry.Type()&os.ModeSymlink != 0 || strings.HasPrefix(name, sharedCacheTrashPrefix) {
			continue
		}
		info, err := h.root.Lstat(name)
		if err != nil || sameIdentity(info, h.protected) || checkMountAt(h.root, name, h.mount) != nil {
			continue
		}
		if name == "pnpm" && info.IsDir() {
			if pnpmDir, err := openCheckedChild(h, h.root, "pnpm"); err == nil {
				candidates = scanXDGPnpm(ctx, h, pnpmDir, candidates)
				_ = pnpmDir.Close()
			}
			continue
		}
		if info.IsDir() {
			child, err := openCheckedChild(h, h.root, name)
			if err != nil {
				continue
			}
			switch {
			case name == "virtualenv":
				candidates = scanSharedCacheTree(ctx, h, child, []string{name}, virtualenvRule, candidates)
			case slices.Contains(singleFileXDGCaches, name):
				candidates = scanSharedCacheDir(ctx, h, child, []string{name}, candidates)
			default:
				if age, ok := newestEntry(ctx, h, child, info.ModTime()); ok {
					candidates = append(candidates, sharedCacheEntry{
						cache: h, rel: []string{name}, info: info, age: age, isUnit: true,
						fullPath: filepath.Join(h.path, name), byNewest: true,
					})
				}
			}
			_ = child.Close()
			continue
		}
		if info.Mode().IsRegular() {
			candidates = append(candidates, sharedCacheEntry{
				cache: h, rel: []string{name}, info: info, age: info.ModTime(),
			})
		}
	}
	return candidates
}

func scanXDGPnpm(ctx context.Context, h *sharedCacheHandle, pnpmDir *os.Root,
	candidates []sharedCacheEntry,
) []sharedCacheEntry {
	entries, err := fs.ReadDir(pnpmDir.FS(), ".")
	if err != nil {
		return candidates
	}
	for _, entry := range entries {
		if ctx.Err() != nil {
			return candidates
		}
		name := entry.Name()
		if entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		info, err := pnpmDir.Lstat(name)
		if err != nil || sameIdentity(info, h.protected) || checkMountAt(pnpmDir, name, h.mount) != nil {
			continue
		}
		if name == "dlx" && info.IsDir() {
			if dlxDir, err := openCheckedChild(h, pnpmDir, "dlx"); err == nil {
				candidates = scanPnpmDLX(ctx, h, dlxDir, candidates)
				_ = dlxDir.Close()
			}
			continue
		}
		if info.IsDir() {
			if child, err := openCheckedChild(h, pnpmDir, name); err == nil {
				candidates = scanSharedCacheDir(ctx, h, child, []string{"pnpm", name}, candidates)
				_ = child.Close()
			}
			continue
		}
		if info.Mode().IsRegular() {
			candidates = append(candidates, sharedCacheEntry{
				cache: h, rel: []string{"pnpm", name}, info: info, age: info.ModTime(),
			})
		}
	}
	return candidates
}

// scanPnpmDLX scans xdg/pnpm/dlx/<hash> units. Age is taken from the pkg symlink mtime (lstat) or
// pnpm-lock.yaml in an immediate prepare-dir child, falling back to the unit dir's own mtime.
func scanPnpmDLX(ctx context.Context, h *sharedCacheHandle, dlxDir *os.Root,
	candidates []sharedCacheEntry,
) []sharedCacheEntry {
	entries, err := fs.ReadDir(dlxDir.FS(), ".")
	if err != nil {
		return candidates
	}
	for _, entry := range entries {
		if ctx.Err() != nil {
			return candidates
		}
		name := entry.Name()
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || strings.HasPrefix(name, ".") {
			continue
		}
		info, err := dlxDir.Lstat(name)
		if err != nil || !info.IsDir() || sameIdentity(info, h.protected) || checkMountAt(dlxDir, name, h.mount) != nil {
			continue
		}
		age := info.ModTime()
		if unitRoot, err := openCheckedChild(h, dlxDir, name); err == nil {
			var (
				found    bool
				bestTime time.Time
			)
			if pkgInfo, err := unitRoot.Lstat("pkg"); err == nil {
				found = true
				bestTime = pkgInfo.ModTime()
			}
			if children, err := fs.ReadDir(unitRoot.FS(), "."); err == nil {
				for _, child := range children {
					if !child.IsDir() || child.Type()&os.ModeSymlink != 0 || strings.HasPrefix(child.Name(), ".") {
						continue
					}
					if prepRoot, err := openCheckedChild(h, unitRoot, child.Name()); err == nil {
						if lf, err := prepRoot.Lstat("pnpm-lock.yaml"); err == nil && lf.Mode().IsRegular() {
							if !found || lf.ModTime().After(bestTime) {
								found = true
								bestTime = lf.ModTime()
							}
						}
						_ = prepRoot.Close()
					}
				}
			}
			_ = unitRoot.Close()
			if found {
				age = bestTime
			}
		}
		rel := []string{"pnpm", "dlx", name}
		candidates = append(candidates, sharedCacheEntry{
			cache:    h,
			rel:      rel,
			info:     info,
			age:      age,
			isUnit:   true,
			fullPath: filepath.Join(h.path, "pnpm", "dlx", name),
		})
	}
	return candidates
}

// scanUnitChildren collects immediate non-dot subdirectories of parent as whole units.
func scanUnitChildren(ctx context.Context, h *sharedCacheHandle, parent *os.Root, prefix, markers []string,
	siblings func(name string) []string, skip func(name string) bool, candidates []sharedCacheEntry,
) []sharedCacheEntry {
	entries, err := fs.ReadDir(parent.FS(), ".")
	if err != nil {
		return candidates
	}
	for _, entry := range entries {
		if ctx.Err() != nil {
			return candidates
		}
		name := entry.Name()
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || strings.HasPrefix(name, ".") {
			continue
		}
		if skip != nil && skip(name) {
			continue
		}
		info, err := parent.Lstat(name)
		if err != nil || !info.IsDir() || sameIdentity(info, h.protected) || checkMountAt(parent, name, h.mount) != nil {
			continue
		}
		age := info.ModTime()
		if len(markers) > 0 {
			if unitRoot, err := openCheckedChild(h, parent, name); err == nil {
				age = markerAge(unitRoot, age, markers)
				_ = unitRoot.Close()
			}
		}
		var sibs []string
		if siblings != nil {
			sibs = siblings(name)
		}
		rel := append(slices.Clone(prefix), name)
		candidates = append(candidates, sharedCacheEntry{
			cache:        h,
			rel:          rel,
			info:         info,
			age:          age,
			isUnit:       true,
			fullPath:     filepath.Join(append([]string{h.path}, rel...)...),
			siblingFiles: sibs,
		})
	}
	return candidates
}

// scanNestedUnitChildren scans two-level unit layouts: parent/<group>/<unit>.
func scanNestedUnitChildren(ctx context.Context, h *sharedCacheHandle, parent *os.Root, prefix, markers []string,
	candidates []sharedCacheEntry,
) []sharedCacheEntry {
	groups, err := fs.ReadDir(parent.FS(), ".")
	if err != nil {
		return candidates
	}
	for _, group := range groups {
		if ctx.Err() != nil {
			return candidates
		}
		gName := group.Name()
		if !group.IsDir() || group.Type()&os.ModeSymlink != 0 || strings.HasPrefix(gName, ".") {
			continue
		}
		groupDir, err := openCheckedChild(h, parent, gName)
		if err != nil {
			continue
		}
		candidates = scanUnitChildren(ctx, h, groupDir, append(slices.Clone(prefix), gName), markers, nil, nil, candidates)
		_ = groupDir.Close()
	}
	return candidates
}

// markerAge returns the newest mtime among any existing regular marker files inside unitRoot, or fallback if none exist.
func markerAge(unitRoot *os.Root, fallback time.Time, markers []string) time.Time {
	var (
		found bool
		best  time.Time
	)
	for _, m := range markers {
		info, err := unitRoot.Lstat(m)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if !found || info.ModTime().After(best) {
			found = true
			best = info.ModTime()
		}
	}
	if found {
		return best
	}
	return fallback
}

func openCheckedChild(h *sharedCacheHandle, parent *os.Root, name string) (*os.Root, error) {
	info, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("not a real directory: %s", name)
	}
	if sameIdentity(info, h.protected) {
		return nil, fmt.Errorf("protected directory: %s", name)
	}
	if err := checkMountAt(parent, name, h.mount); err != nil {
		return nil, err
	}
	child, err := openChild(parent, name)
	if err != nil {
		return nil, err
	}
	opened, err := child.Stat(".")
	if err != nil || !os.SameFile(info, opened) || checkMountAt(child, ".", h.mount) != nil {
		_ = child.Close()
		return nil, fmt.Errorf("directory changed: %s", name)
	}
	return child, nil
}

// removeSharedCacheUnit atomically moves a whole install unit aside on the same volume via Rename before
// recursively deleting it, so concurrent readers never see half an install. On Windows, Rename of an open
// directory fails and leaves it intact. When requireUnused is true, the unit is re-checked against c.InUse
// immediately before renaming.
func (c Caches) removeSharedCacheUnit(ctx context.Context, entry sharedCacheEntry, requireUnused bool) (bool, error) {
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if len(entry.rel) == 0 {
		return false, nil
	}
	h := entry.cache
	parent := h.root
	var opened []*os.Root
	defer func() {
		for i := len(opened) - 1; i >= 0; i-- {
			_ = opened[i].Close()
		}
	}()
	for _, seg := range entry.rel[:len(entry.rel)-1] {
		child, err := openCheckedChild(h, parent, seg)
		if err != nil {
			return false, err
		}
		opened = append(opened, child)
		parent = child
	}
	unitName := entry.rel[len(entry.rel)-1]
	info, err := parent.Lstat(unitName)
	if err != nil {
		return false, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 ||
		!os.SameFile(info, entry.info) || sameIdentity(info, h.protected) {
		return false, nil
	}
	if err := checkMountAt(parent, unitName, h.mount); err != nil {
		return false, err
	}
	if err := CheckTree(ctx, entry.fullPath); err != nil {
		return false, err
	}
	if entry.byNewest {
		dir, err := openCheckedChild(h, parent, unitName)
		if err != nil {
			return false, err
		}
		newest, ok := newestEntry(ctx, h, dir, info.ModTime())
		_ = dir.Close()
		if !ok || !newest.Equal(entry.age) {
			return false, nil
		}
	}
	if c.InUse != nil {
		inUse, known := c.InUse([]string{entry.fullPath})
		if (requireUnused && !known) || (known && inUse[entry.fullPath]) {
			return false, nil
		}
	} else if requireUnused {
		return false, nil
	}

	trashName := sharedCacheTrashPrefix + platform.NewID("rm")
	if err := parent.Rename(unitName, trashName); err != nil {
		return false, err
	}
	for _, sib := range entry.siblingFiles {
		if sibInfo, err := parent.Lstat(sib); err == nil && sibInfo.Mode().IsRegular() &&
			!sameIdentity(sibInfo, h.protected) && checkMountAt(parent, sib, h.mount) == nil {
			_ = parent.Remove(sib)
		}
	}
	trashInfo, err := parent.Lstat(trashName)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return true, nil
		}
		return true, err
	}
	if err := removeAt(ctx, parent, trashName, h.mount, trashInfo, h.protected); err != nil {
		return true, err
	}
	pruneEmptyParents(h, opened, entry.rel)
	return true, nil
}

// sweepTrashedUnits removes leftover .hypomnema-trash-* directories in every unit-parent directory of h
// left behind by a crash between rename-aside and recursive deletion.
func (c Caches) sweepTrashedUnits(ctx context.Context, h *sharedCacheHandle) {
	sweepDir := func(parent *os.Root) {
		entries, err := fs.ReadDir(parent.FS(), ".")
		if err != nil {
			return
		}
		for _, entry := range entries {
			if ctx.Err() != nil {
				return
			}
			name := entry.Name()
			if !strings.HasPrefix(name, sharedCacheTrashPrefix) || entry.Type()&os.ModeSymlink != 0 {
				continue
			}
			info, err := parent.Lstat(name)
			if err != nil || !info.IsDir() || sameIdentity(info, h.protected) || checkMountAt(parent, name, h.mount) != nil {
				continue
			}
			if err := removeAt(ctx, parent, name, h.mount, info, h.protected); err != nil && !os.IsNotExist(err) {
				if c.Logger != nil {
					c.Logger.WarnContext(ctx, "could not remove trashed shared cache unit",
						slog.String("cache", h.name), slog.String("entry", name), slog.Any("error", err))
				}
			}
		}
	}
	sweepSub := func(parent *os.Root, segments ...string) {
		cur := parent
		var opened []*os.Root
		defer func() {
			for i := len(opened) - 1; i >= 0; i-- {
				_ = opened[i].Close()
			}
		}()
		for _, seg := range segments {
			child, err := openCheckedChild(h, cur, seg)
			if err != nil {
				return
			}
			opened = append(opened, child)
			cur = child
		}
		sweepDir(cur)
	}
	sweepEachChild := func(parent *os.Root, segments ...string) {
		cur := parent
		var opened []*os.Root
		defer func() {
			for i := len(opened) - 1; i >= 0; i-- {
				_ = opened[i].Close()
			}
		}()
		for _, seg := range segments {
			child, err := openCheckedChild(h, cur, seg)
			if err != nil {
				return
			}
			opened = append(opened, child)
			cur = child
		}
		children, err := fs.ReadDir(cur.FS(), ".")
		if err != nil {
			return
		}
		for _, ch := range children {
			if ctx.Err() != nil {
				return
			}
			if !ch.IsDir() || ch.Type()&os.ModeSymlink != 0 || strings.HasPrefix(ch.Name(), ".") {
				continue
			}
			if sub, err := openCheckedChild(h, cur, ch.Name()); err == nil {
				sweepDir(sub)
				_ = sub.Close()
			}
		}
	}

	// sweepTree sweeps every directory of name's tree that rule trims by file, so not the installs themselves.
	var sweepTree func(parent *os.Root, rel []string, rule treeRule)
	sweepTree = func(parent *os.Root, rel []string, rule treeRule) {
		dir, err := openCheckedChild(h, parent, rel[len(rel)-1])
		if err != nil {
			return
		}
		defer dir.Close() //nolint:errcheck // directory handle
		sweepDir(dir)
		entries, err := fs.ReadDir(dir.FS(), ".")
		if err != nil {
			return
		}
		for _, entry := range entries {
			if ctx.Err() != nil {
				return
			}
			child := append(slices.Clone(rel), entry.Name())
			if entry.IsDir() && !strings.HasPrefix(entry.Name(), sharedCacheTrashPrefix) && rule(child) == trimFiles {
				sweepTree(dir, child, rule)
			}
		}
	}

	switch h.name {
	case "corepack":
		sweepEachChild(h.root, "v1")
	case "uv-python", "ms-playwright":
		sweepDir(h.root)
	case "rustup":
		sweepSub(h.root, "toolchains")
	case "cargo":
		sweepEachChild(h.root, "registry", "src")
		sweepEachChild(h.root, "git", "checkouts")
		sweepSub(h.root, "git", "db")
	case "npm":
		sweepSub(h.root, "_npx")
	case "xdg":
		sweepDir(h.root)
		sweepSub(h.root, "pnpm", "dlx")
		sweepTree(h.root, []string{"virtualenv"}, virtualenvRule)
	case "uv":
		entries, err := fs.ReadDir(h.root.FS(), ".")
		if err != nil {
			return
		}
		for _, entry := range entries {
			if ctx.Err() != nil {
				return
			}
			name := entry.Name()
			if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || strings.HasPrefix(name, ".") {
				continue
			}
			switch {
			case strings.HasPrefix(name, "archive-v"),
				strings.HasPrefix(name, "environments-v"),
				strings.HasPrefix(name, "builds-v"):
				sweepSub(h.root, name)
			case strings.HasPrefix(name, "binaries-v"):
				sweepEachChild(h.root, name)
			case strings.HasPrefix(name, "git-v"):
				sweepEachChild(h.root, name, "checkouts")
				sweepSub(h.root, name, "db")
			case strings.HasPrefix(name, "sdists-v"):
				sweepTree(h.root, []string{name}, uvSdistRule)
			}
		}
	}
}

type corepackMarker struct {
	Locator struct {
		Name      string `json:"name"`
		Reference string `json:"reference"`
	} `json:"locator"`
	Bin json.RawMessage `json:"bin"`
}

// binTargets are the files the marker's commands run, by command. It is empty for a layout corepack does not write.
func (m corepackMarker) binTargets() map[string]string {
	var byName map[string]string
	if json.Unmarshal(m.Bin, &byName) == nil {
		return byName
	}
	var names []string
	if json.Unmarshal(m.Bin, &names) != nil {
		return nil
	}
	// A list means one JavaScript file, named by the download URL (corepackUtils.ts:421-428): the reference itself
	// when that is a URL, else the URL of config.json, where only Yarn Berry has a list (.../bin/yarn.js).
	file := ""
	if ref, err := url.Parse(m.Locator.Reference); err == nil && ref.Scheme != "" {
		file = path.Base(ref.Path)
	} else if m.Locator.Name == "yarn" {
		file = "yarn.js"
	}
	if path.Ext(file) != ".js" {
		return nil
	}
	targets := make(map[string]string, len(names))
	for _, name := range names {
		targets[name] = file
	}
	return targets
}

// repairCorepack removes any corepack/v1/<tool>/<version> directory whose .corepack marker is present and
// names a command whose file is missing (corepackUtils.ts:221-235,421-438). Installs in progress (v1/corepack-*)
// and unknown layouts (missing .corepack, a bin corepack does not write) are left alone.
func (c Caches) repairCorepack(ctx context.Context, h *sharedCacheHandle) {
	v1, err := openCheckedChild(h, h.root, "v1")
	if err != nil {
		return
	}
	defer v1.Close() //nolint:errcheck // directory handle

	tools, err := fs.ReadDir(v1.FS(), ".")
	if err != nil {
		return
	}
	for _, tool := range tools {
		if ctx.Err() != nil {
			return
		}
		tName := tool.Name()
		if !tool.IsDir() || tool.Type()&os.ModeSymlink != 0 ||
			strings.HasPrefix(tName, ".") || strings.HasPrefix(tName, "corepack-") {
			continue
		}
		toolDir, err := openCheckedChild(h, v1, tName)
		if err != nil {
			continue
		}
		versions, err := fs.ReadDir(toolDir.FS(), ".")
		if err == nil {
			for _, ver := range versions {
				if ctx.Err() != nil {
					break
				}
				vName := ver.Name()
				if !ver.IsDir() || ver.Type()&os.ModeSymlink != 0 || strings.HasPrefix(vName, ".") {
					continue
				}
				info, err := toolDir.Lstat(vName)
				if err != nil || !info.IsDir() || sameIdentity(info, h.protected) || checkMountAt(toolDir, vName, h.mount) != nil {
					continue
				}
				verRoot, err := openCheckedChild(h, toolDir, vName)
				if err != nil {
					continue
				}
				reason := corepackIncompleteReason(verRoot)
				_ = verRoot.Close()
				if reason == "" {
					continue
				}
				entry := sharedCacheEntry{
					cache:    h,
					rel:      []string{"v1", tName, vName},
					info:     info,
					isUnit:   true,
					fullPath: filepath.Join(h.path, "v1", tName, vName),
				}
				removed, err := c.removeSharedCacheUnit(ctx, entry, false)
				if err != nil && !os.IsNotExist(err) {
					if c.Logger != nil {
						c.Logger.WarnContext(ctx, "could not repair incomplete corepack install",
							slog.String("unit", strings.Join(entry.rel, "/")), slog.Any("error", err))
					}
					continue
				}
				if removed && c.Logger != nil {
					c.Logger.WarnContext(ctx, "removed incomplete shared cache install",
						slog.String("event", "node.cache_repaired"),
						slog.String("cache", "corepack"),
						slog.String("unit", strings.Join(entry.rel, "/")),
						slog.String("reason", reason))
				}
			}
		}
		_ = toolDir.Close()
	}
}

func corepackIncompleteReason(verRoot *os.Root) string {
	info, err := verRoot.Lstat(".corepack")
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxCorepackMarkerBytes {
		return ""
	}
	f, err := verRoot.Open(".corepack")
	if err != nil {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(f, maxCorepackMarkerBytes+1))
	_ = f.Close()
	if err != nil || len(data) > maxCorepackMarkerBytes {
		return ""
	}
	var marker corepackMarker
	if err := json.Unmarshal(data, &marker); err != nil || len(marker.Bin) == 0 {
		return ""
	}
	binMap := marker.binTargets()
	names := make([]string, 0, len(binMap))
	for k := range binMap {
		names = append(names, k)
	}
	slices.Sort(names)
	for _, name := range names {
		raw := binMap[name]
		if raw == "" {
			continue
		}
		clean := filepath.Clean(filepath.FromSlash(raw))
		if filepath.IsAbs(clean) || clean == "." || clean == ".." ||
			strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			continue
		}
		if _, err := verRoot.Lstat(clean); errors.Is(err, os.ErrNotExist) {
			return fmt.Sprintf("missing bin target %q (%s)", name, filepath.ToSlash(clean))
		}
	}
	return ""
}

// repairUVPython removes any uv-python/<key> directory whose bin/python or bin/python3 symlink points to a
// missing interpreter inside the same install directory (uv/crates/uv-python-managed/src/downloads.rs:497-500,648-655).
// In-progress downloads (.temp) and unknown layouts are left alone.
func (c Caches) repairUVPython(ctx context.Context, h *sharedCacheHandle) {
	entries, err := fs.ReadDir(h.root.FS(), ".")
	if err != nil {
		return
	}
	for _, entry := range entries {
		if ctx.Err() != nil {
			return
		}
		name := entry.Name()
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || strings.HasPrefix(name, ".") {
			continue
		}
		info, err := h.root.Lstat(name)
		if err != nil || !info.IsDir() || sameIdentity(info, h.protected) || checkMountAt(h.root, name, h.mount) != nil {
			continue
		}
		unitRoot, err := openCheckedChild(h, h.root, name)
		if err != nil {
			continue
		}
		reason := uvPythonIncompleteReason(unitRoot)
		_ = unitRoot.Close()
		if reason == "" {
			continue
		}
		unit := sharedCacheEntry{
			cache:    h,
			rel:      []string{name},
			info:     info,
			isUnit:   true,
			fullPath: filepath.Join(h.path, name),
		}
		removed, err := c.removeSharedCacheUnit(ctx, unit, false)
		if err != nil && !os.IsNotExist(err) {
			if c.Logger != nil {
				c.Logger.WarnContext(ctx, "could not repair incomplete uv-python install",
					slog.String("unit", name), slog.Any("error", err))
			}
			continue
		}
		if removed && c.Logger != nil {
			c.Logger.WarnContext(ctx, "removed incomplete shared cache install",
				slog.String("event", "node.cache_repaired"),
				slog.String("cache", "uv-python"),
				slog.String("unit", name),
				slog.String("reason", reason))
		}
	}
}

func uvPythonIncompleteReason(unitRoot *os.Root) string {
	binRel := "bin"
	if instInfo, err := unitRoot.Lstat("install"); err == nil && instInfo.IsDir() && instInfo.Mode()&os.ModeSymlink == 0 {
		binRel = filepath.Join("install", "bin")
	}
	binInfo, err := unitRoot.Lstat(binRel)
	if err != nil || !binInfo.IsDir() || binInfo.Mode()&os.ModeSymlink != 0 {
		return ""
	}
	for _, linkName := range []string{"python", "python3"} {
		cur := filepath.Join(binRel, linkName)
		info, err := unitRoot.Lstat(cur)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			continue
		}
		for range maxSymlinkHops {
			target, err := unitRoot.Readlink(cur)
			if err != nil || target == "" || filepath.IsAbs(target) {
				break
			}
			next := filepath.Clean(filepath.Join(filepath.Dir(cur), target))
			if next == "." || next == ".." || strings.HasPrefix(next, ".."+string(filepath.Separator)) {
				break
			}
			nextInfo, err := unitRoot.Lstat(next)
			if errors.Is(err, os.ErrNotExist) {
				return fmt.Sprintf("missing interpreter %s referenced by %s",
					filepath.ToSlash(next), filepath.ToSlash(filepath.Join(binRel, linkName)))
			}
			if err != nil || nextInfo.Mode()&os.ModeSymlink == 0 {
				break
			}
			cur = next
		}
	}
	return ""
}

// newestEntry is the newest mtime of anything in dir's tree, or newest if that is later. ok is false when part of the
// tree cannot be read or is not the cache's to remove.
func newestEntry(ctx context.Context, h *sharedCacheHandle, dir *os.Root, newest time.Time) (_ time.Time, ok bool) {
	entries, err := fs.ReadDir(dir.FS(), ".")
	if err != nil {
		return newest, false
	}
	for _, entry := range entries {
		if ctx.Err() != nil {
			return newest, false
		}
		info, err := dir.Lstat(entry.Name())
		if err != nil {
			return newest, false
		}
		if info.ModTime().After(newest) {
			newest = info.ModTime()
		}
		if !info.IsDir() {
			continue
		}
		child, err := openCheckedChild(h, dir, entry.Name())
		if err != nil {
			return newest, false
		}
		newest, ok = newestEntry(ctx, h, child, newest)
		_ = child.Close()
		if !ok {
			return newest, false
		}
	}
	return newest, true
}

// scanSharedCacheDir collects every file under dir to be evicted on its own.
func scanSharedCacheDir(ctx context.Context, h *sharedCacheHandle, dir *os.Root, prefix []string,
	candidates []sharedCacheEntry,
) []sharedCacheEntry {
	return scanSharedCacheTree(ctx, h, dir, prefix, func([]string) treeAction { return trimFiles }, candidates)
}

// scanSharedCacheTree collects the files under dir and the directories rule keeps whole. Such a directory is as old
// as itself or the directory it was put in, whichever is newer: a rename into place may bring an archive's mtime.
func scanSharedCacheTree(ctx context.Context, h *sharedCacheHandle, dir *os.Root, prefix []string, rule treeRule,
	candidates []sharedCacheEntry,
) []sharedCacheEntry {
	if ctx.Err() != nil {
		return candidates
	}
	entries, err := fs.ReadDir(dir.FS(), ".")
	if err != nil {
		return candidates
	}
	for _, entry := range entries {
		if ctx.Err() != nil {
			return candidates
		}
		if entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, sharedCacheTrashPrefix) {
			continue
		}
		info, err := dir.Lstat(name)
		if err != nil || sameIdentity(info, h.protected) || checkMountAt(dir, name, h.mount) != nil {
			continue
		}
		rel := append(slices.Clone(prefix), name)
		action := rule(rel)
		if action == leaveAlone {
			continue
		}
		if info.IsDir() && action == trimWhole {
			placed, err := dir.Stat(".")
			if err != nil {
				continue
			}
			age := info.ModTime()
			if placed.ModTime().After(age) {
				age = placed.ModTime()
			}
			candidates = append(candidates, sharedCacheEntry{
				cache: h, rel: rel, info: info, age: age, isUnit: true,
				fullPath: filepath.Join(append([]string{h.path}, rel...)...),
			})
			continue
		}
		if info.IsDir() {
			if child, err := openCheckedChild(h, dir, name); err == nil {
				candidates = scanSharedCacheTree(ctx, h, child, rel, rule, candidates)
				_ = child.Close()
			}
			continue
		}
		if info.Mode().IsRegular() {
			candidates = append(candidates, sharedCacheEntry{
				cache: h, rel: rel, info: info, age: info.ModTime(),
			})
		}
	}
	return candidates
}

func removeSharedCacheEntry(ctx context.Context, entry sharedCacheEntry) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if len(entry.rel) == 0 {
		return nil
	}
	h := entry.cache
	parent := h.root
	var opened []*os.Root
	defer func() {
		for i := len(opened) - 1; i >= 0; i-- {
			_ = opened[i].Close()
		}
	}()
	for _, seg := range entry.rel[:len(entry.rel)-1] {
		if err := checkMountAt(parent, seg, h.mount); err != nil {
			return err
		}
		child, err := openChild(parent, seg)
		if err != nil {
			return err
		}
		opened = append(opened, child)
		if err := checkMountAt(child, ".", h.mount); err != nil {
			return err
		}
		parent = child
	}
	fileName := entry.rel[len(entry.rel)-1]
	info, err := parent.Lstat(fileName)
	if err != nil {
		return err
	}
	if !unchangedCacheEntry(info, entry.info) || sameIdentity(info, h.protected) {
		return nil
	}
	if err := checkMountAt(parent, fileName, h.mount); err != nil {
		return err
	}
	if err := parent.Remove(fileName); err != nil {
		if errors.Is(err, os.ErrPermission) {
			if pInfo, statErr := parent.Stat("."); statErr == nil && pInfo.Mode().Perm()&0o200 == 0 {
				if ownerWritable(parent, pInfo) == nil {
					err = parent.Remove(fileName)
				}
			}
		}
		if err != nil {
			return err
		}
	}
	pruneEmptyParents(h, opened, entry.rel)
	return nil
}

// pruneEmptyParents removes the directories of rel that its removal left empty, deepest first and never the cache's
// root. opened holds the handle of each of them. Only these are looked at: an empty directory elsewhere may belong
// to an install that stays, or to one in progress.
func pruneEmptyParents(h *sharedCacheHandle, opened []*os.Root, rel []string) {
	for i := len(opened) - 1; i >= 0; i-- {
		name := rel[i]
		if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "__") {
			return
		}
		parent := h.root
		if i > 0 {
			parent = opened[i-1]
		}
		info, err := parent.Lstat(name)
		if err != nil || !info.IsDir() || sameIdentity(info, h.protected) || checkMountAt(parent, name, h.mount) != nil {
			return
		}
		_ = opened[i].Close() // Windows removes no open directory
		// Remove fails, and ends this, when the directory is not empty.
		if parent.Remove(name) != nil {
			return
		}
	}
}
