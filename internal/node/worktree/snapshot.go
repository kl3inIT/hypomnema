package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// SnapshotDir is where Discard saves a removed worktree's changes, under the node's home, as <run>/<task>.patch.
const SnapshotDir = "worktree-snapshots"

// The untracked files a Snapshot leaves out: one over this size, and every one in a directory holding at least
// snapshotMaxDirFiles of them. Codex's defaults for its ghost snapshots (codex-rs/core/src/config/mod.rs:255-256 at
// dbc9facb6144; codex-rs/utils/git/src/ghost_commits.rs:200-240,510-620 at rust-v0.90.0).
const (
	snapshotMaxFileBytes = 10 << 20
	snapshotMaxDirFiles  = 200
)

// Snapshot is what Discard saved of a worktree before removing it: a binary patch against its HEAD that `git apply`
// restores, holding its tracked changes and untracked files, ignored files left out.
type Snapshot struct {
	Path  string
	Bytes int64
	// LeftOut counts the untracked files the snapshot's limits left out.
	LeftOut int
}

// saveSnapshot saves the worktree's changes as Codex's ghost snapshot gathers them (ghost_commits.rs:340-420 at
// rust-v0.90.0): a scratch index seeded from HEAD, every change added to it, and here its diff against HEAD written
// to a file. The objects that adding writes go to a scratch object directory, so the shared mirror is not changed.
func (m Maker) saveSnapshot(ctx context.Context, gitPath, path, mirror string) (Snapshot, error) {
	runDir := filepath.Base(filepath.Dir(path))
	task := filepath.Base(path)
	if runDir == "." || runDir == ".." || task == "." || task == ".." {
		return Snapshot{}, errors.New("the worktree's path names no Run and Task")
	}
	dir := filepath.Join(m.Root, SnapshotDir, runDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Snapshot{}, err
	}
	scratch, err := os.MkdirTemp(dir, ".snapshot-")
	if err != nil {
		return Snapshot{}, err
	}
	defer os.RemoveAll(scratch) //nolint:errcheck // a scratch directory of this call

	objects := filepath.Join(scratch, "objects")
	if err := os.Mkdir(objects, 0o700); err != nil {
		return Snapshot{}, err
	}
	env := []string{
		"GIT_INDEX_FILE=" + filepath.Join(scratch, "index"),
		"GIT_OBJECT_DIRECTORY=" + objects,
		"GIT_ALTERNATE_OBJECT_DIRECTORIES=" + filepath.Join(mirror, "objects"),
		"GIT_LITERAL_PATHSPECS=1",
		"LC_ALL=C",
	}
	git := func(stdin []byte, stdout *os.File, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, gitPath, //nolint:gosec // fixed git command in a checked worktree
			append(append(append(gitOptions(false), checkpointIndexConfig...), "-C", path), args...)...)
		cmd.Env = append(append(os.Environ(), "GIT_TERMINAL_PROMPT=0"), env...)
		var out, stderr bytes.Buffer
		cmd.Stdin = bytes.NewReader(stdin)
		cmd.Stdout = &out
		if stdout != nil {
			cmd.Stdout = stdout
		}
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
		}
		return out.Bytes(), nil
	}

	head, err := resolveCommitRef(ctx, path, "HEAD")
	if err != nil {
		return Snapshot{}, err
	}
	if head != "" {
		if _, err := git(nil, nil, "read-tree", head); err != nil {
			return Snapshot{}, err
		}
	}
	if _, err := git(nil, nil, "add", "--update", "--", "."); err != nil {
		return Snapshot{}, err
	}
	others, err := git(nil, nil, "ls-files", "--others", "--exclude-standard", "-z", "--", ".")
	if err != nil {
		return Snapshot{}, err
	}
	kept, leftOut := snapshotUntracked(path, others)
	if len(kept) > 0 {
		if _, err := git(kept, nil, "add", "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
			return Snapshot{}, err
		}
	}

	patch, err := os.CreateTemp(scratch, "patch")
	if err != nil {
		return Snapshot{}, err
	}
	defer patch.Close() //nolint:errcheck // closed below; this covers an early return
	_, err = git(nil, patch, "diff", "--cached", "--binary", "--no-color", "--no-ext-diff", "--no-textconv",
		"--src-prefix=a/", "--dst-prefix=b/")
	if err != nil {
		return Snapshot{}, err
	}
	if err := patch.Sync(); err != nil {
		return Snapshot{}, err
	}
	info, err := patch.Stat()
	if err != nil {
		return Snapshot{}, err
	}
	if err := patch.Close(); err != nil {
		return Snapshot{}, err
	}
	target := filepath.Join(dir, task+".patch")
	if err := os.Rename(patch.Name(), target); err != nil {
		return Snapshot{}, err
	}
	if err := syncDir(dir); err != nil {
		return Snapshot{}, err
	}
	return Snapshot{Path: target, Bytes: info.Size(), LeftOut: leftOut}, nil
}

// snapshotUntracked splits the untracked files `git ls-files -z` named into those a snapshot keeps, NUL-separated,
// and the count it leaves out. It skips directories (untracked nested Git repositories; Codex
// ghost_commits.rs:572-574) and counts files per non-root parent directory (ghost_commits.rs:200-240,633 at
// rust-v0.90.0).
func snapshotUntracked(root string, listed []byte) ([]byte, int) {
	var files []string
	perDir := map[string]int{}
	for name := range strings.SplitSeq(string(listed), "\x00") {
		if name == "" || strings.HasSuffix(name, "/") || isDir(filepath.Join(root, name)) {
			continue
		}
		files = append(files, name)
		if dir := filepath.Dir(filepath.FromSlash(name)); dir != "." {
			perDir[dir]++
		}
	}
	var kept []byte
	leftOut := 0
	for _, name := range files {
		dir := filepath.Dir(filepath.FromSlash(name))
		if (dir != "." && perDir[dir] >= snapshotMaxDirFiles) || tooLarge(filepath.Join(root, name)) {
			leftOut++
			continue
		}
		kept = append(append(kept, name...), 0)
	}
	return kept, leftOut
}

func isDir(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir()
}

func tooLarge(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().Type()&fs.ModeType == 0 && info.Size() > snapshotMaxFileBytes
}
