package worktree

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Clean removes a stopped Dispatch's worktree; its branch stays. It holds the worktree path's lock, and the
// mirror's lock while Git changes the mirror, as Ensure does (issue #868). The cleanup's Git process holds
// both locks too, so they stay held until it exits even if the node dies first.
func (m Maker) Clean(ctx context.Context, path string, hasRepo bool, stopped func() bool) error {
	return m.cleanLocked(ctx, path, hasRepo, "", stopped)
}

// CleanMerged removes an open Run's worktree whose pull request merged at mergedHead (issue #1472, section 1), with
// every check Clean makes, and two more, made with the others and again right before Git removes it: its HEAD is
// mergedHead (t3code, apps/server/src/storageCleanup.ts:299-317), and it holds no ignored file or folder but
// node_modules folders (t3code's "Any local files", storageCleanup.ts:976; owner, 2026-11-30). Its branch stays,
// so the next Ensure makes it again from that branch.
func (m Maker) CleanMerged(ctx context.Context, path, mergedHead string, stopped func() bool) error {
	if !nodeproto.ValidCommit(mergedHead) {
		return fmt.Errorf("%w: not a merged head", diskguard.ErrHeadDiffers)
	}
	return m.cleanLocked(ctx, path, true, mergedHead, stopped)
}

func (m Maker) cleanLocked(ctx context.Context, path string, hasRepo bool, mergedHead string, stopped func() bool,
) error {
	state, err := m.lockPath("worktree", path)
	if err != nil {
		return err
	}
	worktree, err := openMirrorLock(ctx, state)
	if err != nil {
		return err
	}
	defer func() { _ = worktree.Close() }()

	if err := m.clean(ctx, path, hasRepo, mergedHead, stopped, worktree); err != nil {
		return err
	}
	// A worktree left in place, because its Dispatch was not stopped, keeps its pending marker.
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return removeIfPresent(state + ".pending")
}

func (m Maker) clean(
	ctx context.Context, path string, hasRepo bool, mergedHead string, stopped func() bool, worktree *mirrorLock,
) error {
	allowed := filepath.Join(m.Root, "worktrees")
	if err := diskguard.CheckTree(ctx, path); err != nil {
		return err
	}

	if !hasRepo {
		if _, err := os.Lstat(filepath.Join(path, ".git")); !errors.Is(err, os.ErrNotExist) {
			return errors.New("the disposable worktree has a .git entry")
		}

		var refused error
		err := diskguard.RemoveManagedTree(ctx, path, m.Root, allowed, func() bool {
			if !stopped() {
				return false
			}
			if _, err := os.Lstat(filepath.Join(path, ".git")); !errors.Is(err, os.ErrNotExist) {
				refused = errors.New("the disposable worktree has a .git entry")
				return false
			}
			return true
		})
		return errors.Join(err, refused)
	}

	mirror, admin, err := m.managedMirror(path)
	if err != nil {
		return err
	}

	if !diskguard.ScopeAvailable() {
		return errors.New("git worktree cleanup needs filesystem confinement")
	}
	dirs := []string{path, filepath.Dir(path), admin, filepath.Dir(admin)}
	scopes := make([]diskguard.Scope, 0, len(dirs))
	for index, dir := range dirs {
		handle, err := diskguard.OpenDirFile(dir)
		if err != nil {
			return err
		}
		defer handle.Close() //nolint:errcheck // directory handle
		scopes = append(scopes, diskguard.Scope{Dir: handle, OnlyRmdir: index == 1 || index == 3})
	}
	gitPath, err := exec.LookPath("git")
	if err != nil {
		return err
	}
	if !stopped() {
		return diskguard.ErrInUse
	}
	if err := cleanStatus(ctx, gitPath, path); err != nil {
		return err
	}
	if err := mergedStatus(ctx, gitPath, path, mergedHead); err != nil {
		return err
	}
	if !stopped() {
		return diskguard.ErrInUse
	}
	if err := diskguard.CheckTree(ctx, path); err != nil {
		return err
	}
	if err := diskguard.Protect(ctx, path, m.Root, allowed); err != nil {
		return err
	}
	if err := diskguard.CheckTree(ctx, admin); err != nil {
		return err
	}
	if err := diskguard.Protect(ctx, admin, m.Root, admin); err != nil {
		return err
	}
	if checked, metadata, err := m.managedMirror(path); err != nil || checked != mirror || metadata != admin {
		return errors.New("the worktree or its mirror changed")
	}
	for index, dir := range dirs {
		opened, err := scopes[index].Dir.Stat()
		current, pathErr := os.Lstat(dir)
		if err != nil || pathErr != nil || !diskguard.RealDir(dir) || !os.SameFile(opened, current) {
			return fmt.Errorf("the cleanup directory changed: %s", dir)
		}
	}
	if diskguard.DryRun(ctx) {
		return nil
	}
	// Git unlinks without making a read-only directory writable, so an ignored Go module cache would stop it half
	// way, after the .git file went (issue #1472).
	if err := diskguard.MakeTreeWritable(ctx, path, m.Root, allowed); err != nil {
		return err
	}
	lock, err := m.lockMirror(ctx, mirror)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	// An open Run's worktree is checked again right before Git removes it: an ignored file made meanwhile keeps it.
	if mergedHead != "" {
		if err := cleanStatus(ctx, gitPath, path); err != nil {
			return err
		}
		if err := mergedStatus(ctx, gitPath, path, mergedHead); err != nil {
			return err
		}
		if !stopped() {
			return diskguard.ErrInUse
		}
	}
	remove, err := diskguard.ScopedCommand(ctx, scopes, gitPath,
		"-c", "status.showUntrackedFiles=all", "-c", "core.fsmonitor=false", "-C", mirror, "worktree", "remove", "--", path)
	if err != nil {
		return err
	}
	// After the directory handles: the confinement helper reads only those, and Git inherits the locks.
	worktree.inherit(remove)
	lock.inherit(remove)
	if output, err := remove.CombinedOutput(); err != nil {
		return fmt.Errorf("git worktree remove: %w: %s", err, output)
	}
	return nil
}

func cleanStatus(ctx context.Context, gitPath, path string) error {
	//nolint:gosec // checked worktree
	flags, err := exec.CommandContext(ctx, gitPath, "-C", path, "ls-files", "-v", "-z").Output()
	if err != nil {
		return err
	}
	for entry := range strings.SplitSeq(string(flags), "\x00") {
		if entry != "" && entry[0] != 'H' {
			return fmt.Errorf("%w: index flags or entries that can hide tracked changes", diskguard.ErrDirty)
		}
	}
	args := []string{"--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "core.ignoreStat=false",
		"-c", "core.trustCtime=true", "-c", "core.checkStat=default", "-c", "core.fileMode=true", "-C", path, "status", "--porcelain=v1",
		"--untracked-files=all", "--ignore-submodules=none"}
	status, err := exec.CommandContext(ctx, gitPath, args...).Output() //nolint:gosec // checked worktree
	if err != nil {
		return err
	}
	if len(status) != 0 {
		return fmt.Errorf("%w: tracked or untracked changes", diskguard.ErrDirty)
	}
	return nil
}

// mergedStatus checks an open Run's worktree against the rule of issue #1472, section 1; nothing for another
// worktree (mergedHead empty). Its HEAD must be mergedHead, and Git's status, with ignored paths as they match a
// pattern (an ignored folder is one entry, never its contents), may list nothing but node_modules folders.
func mergedStatus(ctx context.Context, gitPath, path, mergedHead string) error {
	if mergedHead == "" {
		return nil
	}
	safe := []string{"--no-optional-locks", "-c", "core.fsmonitor=false", "-C", path}
	//nolint:gosec // checked worktree
	head, err := exec.CommandContext(ctx, gitPath, append(slices.Clone(safe), "rev-parse", "--verify", "--quiet",
		"HEAD^{commit}")...).Output()
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(head)) != mergedHead {
		return diskguard.ErrHeadDiffers
	}
	args := append(slices.Clone(safe), "-c", "core.ignoreStat=false", "-c", "core.trustCtime=true",
		"-c", "core.checkStat=default", "-c", "core.fileMode=true", "-c", "status.showUntrackedFiles=all",
		"status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignored=matching", "--ignore-submodules=none")
	status, err := exec.CommandContext(ctx, gitPath, args...).Output() //nolint:gosec // checked worktree
	if err != nil {
		return err
	}
	for entry := range strings.SplitSeq(string(status), "\x00") {
		ignored, ok := strings.CutPrefix(entry, "!! ")
		switch {
		case entry == "":
		case !ok:
			return fmt.Errorf("%w: tracked or untracked changes", diskguard.ErrDirty)
		case !strings.HasSuffix(ignored, "/") || filepath.Base(ignored) != "node_modules":
			return diskguard.ErrIgnoredFiles
		}
	}
	return nil
}

func (m Maker) managedMirror(path string) (string, string, error) {
	marker := filepath.Join(path, ".git")
	file, err := readLinkFile(marker)
	if err != nil {
		return "", "", err
	}

	admin, ok := strings.CutPrefix(file, "gitdir: ")
	if ok && !filepath.IsAbs(admin) {
		admin = filepath.Join(filepath.Dir(marker), admin)
	}
	worktrees := filepath.Dir(admin)
	mirror := filepath.Dir(worktrees)
	repos := filepath.Join(m.Root, "repos")
	if !ok || !strings.HasPrefix(mirror, repos+string(filepath.Separator)) || !strings.HasSuffix(mirror, ".git") ||
		filepath.Base(worktrees) != "worktrees" || !diskguard.RealDir(admin) {
		return "", "", errors.New("not a linked worktree of a managed mirror")
	}

	backlink, err := readLinkFile(filepath.Join(admin, "gitdir"))
	if err == nil && !filepath.IsAbs(backlink) {
		backlink = filepath.Join(admin, backlink)
	}
	resolved, resolveErr := filepath.EvalSymlinks(backlink)
	if err != nil || resolveErr != nil || resolved != marker || backlink != marker {
		return "", "", errors.New("the managed mirror does not point back to this worktree")
	}
	if _, err := os.Lstat(filepath.Join(admin, "locked")); !errors.Is(err, os.ErrNotExist) {
		return "", "", errors.New("the Git worktree is locked or its lock could not be checked")
	}

	return mirror, admin, nil
}

func readLinkFile(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 8192 {
		return "", errors.New("missing or invalid Git worktree metadata")
	}

	raw, err := os.ReadFile(path) //nolint:gosec // the checked worktree metadata file
	return strings.TrimSpace(string(raw)), err
}
