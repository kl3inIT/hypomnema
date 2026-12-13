package worktree

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
)

// HeadState records a worktree's HEAD position before a read-only Dispatch starts (issue #2702 part 2).
type HeadState struct {
	// Branch is the local branch name (without refs/heads/), or empty when HEAD is detached.
	Branch string `json:"branch,omitempty"`
	// HeadOID is the commit object ID HEAD pointed to.
	HeadOID string `json:"head_oid"`
}

// ReadOnlyRestore reports whether a read-only worktree drifted during a Dispatch and was restored.
type ReadOnlyRestore struct {
	Restored     bool
	BranchBefore string
	BranchAfter  string
	HeadBefore   string
	HeadAfter    string
	DirtyEntries int
}

// SnapshotHead reads the worktree's current branch (if attached) and HEAD commit OID.
func (m Maker) SnapshotHead(ctx context.Context, path string) (HeadState, error) {
	if !filepath.IsAbs(path) {
		return HeadState{}, fmt.Errorf("the worktree %q is not absolute", path)
	}

	unlock, err := m.lockWorktree(ctx, path)
	if err != nil {
		return HeadState{}, err
	}
	defer unlock()

	return readHeadState(ctx, path)
}

// VerifyAndRestoreReadOnly checks whether a read-only worktree's HEAD, index, or working tree drifted from want
// and restores it if so (issue #2702 part 2). A clean worktree at the recorded HEAD is left untouched.
//
// Inferred from t3code's turn-boundary snapshot/restore (GitVcsDriver.ts:2270-2475) and CI runners' clean-checkout
// reset (actions/checkout git-directory-helper.ts:88-105, Buildkite checkout_attempt.go:196-204): enforcing this on
// the node guarantees no linked-worktree checkout (such as `cp -a` + `git checkout` in a scratch copy) or stray edit
// leaves a reviewer's worktree dirty across any runtime.
func (m Maker) VerifyAndRestoreReadOnly(
	ctx context.Context, path string, want HeadState,
) (ReadOnlyRestore, error) {
	if !filepath.IsAbs(path) {
		return ReadOnlyRestore{}, fmt.Errorf("the worktree %q is not absolute", path)
	}
	if want.HeadOID == "" {
		return ReadOnlyRestore{}, errors.New("pre-turn head commit oid is empty")
	}

	unlock, err := m.lockWorktree(ctx, path)
	if err != nil {
		return ReadOnlyRestore{}, err
	}
	defer unlock()

	cur, err := readHeadState(ctx, path)
	if err != nil {
		return ReadOnlyRestore{}, err
	}

	dirty, err := countDirtyEntries(ctx, path)
	if err != nil {
		return ReadOnlyRestore{}, err
	}

	res := ReadOnlyRestore{
		BranchBefore: want.Branch,
		BranchAfter:  cur.Branch,
		HeadBefore:   want.HeadOID,
		HeadAfter:    cur.HeadOID,
		DirtyEntries: dirty,
	}

	if cur.Branch == want.Branch && cur.HeadOID == want.HeadOID && dirty == 0 {
		return res, nil
	}

	var checkoutArgs []string
	checkoutArgs = append(checkoutArgs, checkpointLongPaths...)
	if want.Branch != "" {
		checkoutArgs = append(checkoutArgs, "checkout", "--force", "--quiet", "-B", want.Branch, want.HeadOID)
	} else {
		checkoutArgs = append(checkoutArgs, "checkout", "--force", "--quiet", "--detach", want.HeadOID)
	}
	if _, err := runCheckpointGit(ctx, path, []string{"LC_ALL=C"}, checkoutArgs...); err != nil {
		return res, fmt.Errorf("restoring read-only worktree HEAD: %w", err)
	}

	// Remove untracked files, directories, and nested git repositories; repeat up to maxCleanPasses because
	// removing an untracked .gitignore can unmask more files.
	cleanArgs := append(append([]string{}, checkpointLongPaths...), "clean", "-ffd", "--", ".")
	for pass := range maxCleanPasses {
		cleanOut, err := runCheckpointGit(ctx, path, []string{"LC_ALL=C"}, cleanArgs...)
		if err != nil {
			return res, fmt.Errorf("cleaning untracked files in read-only worktree: %w", err)
		}
		if !hasLinePrefix(string(cleanOut), "Removing ") {
			break
		}
		if pass == maxCleanPasses-1 {
			dryArgs := append(append([]string{}, checkpointLongPaths...), "clean", "-ffdn", "--", ".")
			remaining, dryErr := runCheckpointGit(ctx, path, []string{"LC_ALL=C"}, dryArgs...)
			if dryErr != nil {
				return res, fmt.Errorf("checking remaining untracked files in read-only worktree: %w", dryErr)
			}
			if hasLinePrefix(string(remaining), "Would remove ") {
				return res, errors.New("could not clean read-only worktree: untracked files remain")
			}
		}
	}

	res.Restored = true
	return res, nil
}

func readHeadState(ctx context.Context, path string) (HeadState, error) {
	headOID, err := resolveCommitRef(ctx, path, "HEAD")
	if err != nil {
		return HeadState{}, err
	}
	if headOID == "" {
		return HeadState{}, errors.New("worktree has no HEAD commit")
	}

	branch, err := readSymbolicBranch(ctx, path)
	if err != nil {
		return HeadState{}, err
	}

	return HeadState{Branch: branch, HeadOID: headOID}, nil
}

func readSymbolicBranch(ctx context.Context, path string) (string, error) {
	out, err := runCheckpointGit(ctx, path, nil, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() == 1 && ctx.Err() == nil {
			return "", nil
		}
		return "", fmt.Errorf("reading symbolic HEAD: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

func countDirtyEntries(ctx context.Context, path string) (int, error) {
	// Match worktree cleanup's status flags (cleanup.go:174) so a clean check here guarantees cleanup can remove it.
	out, err := runCheckpointGit(ctx, path, []string{"GIT_OPTIONAL_LOCKS=0", "LC_ALL=C"},
		"--no-optional-locks", "-c", "core.quotepath=off", "-c", "core.trustCtime=true",
		"-c", "core.checkStat=default", "-c", "core.fileMode=true",
		"status", "--porcelain=v1")
	if err != nil {
		return 0, fmt.Errorf("checking read-only worktree status: %w", err)
	}

	trimmed := strings.TrimRight(string(out), "\r\n")
	if trimmed == "" {
		return 0, nil
	}
	return strings.Count(trimmed, "\n") + 1, nil
}
