package worktree

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// HeadState records a worktree's HEAD position and pre-turn filesystem baseline before a read-only Dispatch starts
// (issue #2702 part 2).
type HeadState struct {
	// Branch is the local branch name (without refs/heads/), or empty when HEAD is detached.
	Branch string `json:"branch,omitempty"`
	// HeadOID is the commit object ID HEAD pointed to.
	HeadOID string `json:"head_oid"`
	// TreeOID is the Git tree object ID of the pre-turn working tree (tracked + non-ignored untracked files)
	// when the worktree was non-clean before the Dispatch started (for example, files written by scripts.setup).
	TreeOID string `json:"tree_oid,omitempty"`
	// StatusRaw is the pre-turn `git status --porcelain=v1 -z --untracked-files=all --ignore-submodules=none` output.
	StatusRaw string `json:"status_raw,omitempty"`
	// IndexFlags are any non-'H' `git ls-files -v -z` entries present before the Dispatch started.
	IndexFlags []string `json:"index_flags,omitempty"`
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

// SnapshotHead reads the worktree's current branch (if attached), HEAD commit OID, and pre-turn status baseline
// so VerifyAndRestoreReadOnly only undoes changes made during the Dispatch and preserves pre-existing setup output.
func (m Maker) SnapshotHead(ctx context.Context, path string) (HeadState, error) {
	if !filepath.IsAbs(path) {
		return HeadState{}, fmt.Errorf("the worktree %q is not absolute", path)
	}

	unlock, err := m.lockWorktree(ctx, path)
	if err != nil {
		return HeadState{}, err
	}
	defer unlock()

	state, err := readHeadState(ctx, path)
	if err != nil {
		return HeadState{}, err
	}

	st, err := readWorktreeStatus(ctx, "git", path)
	if err != nil {
		return HeadState{}, fmt.Errorf("reading pre-turn worktree status: %w", err)
	}
	state.StatusRaw = st.StatusRaw
	state.IndexFlags = st.IndexFlags

	if st.StatusRaw != "" || len(st.IndexFlags) > 0 {
		treeOID, err := captureWorkingTreeOID(ctx, path, state.HeadOID)
		if err != nil {
			return HeadState{}, fmt.Errorf("capturing pre-turn worktree baseline: %w", err)
		}
		state.TreeOID = treeOID
	}

	return state, nil
}

// VerifyAndRestoreReadOnly checks whether a read-only worktree's HEAD, index, index flags, or working tree drifted
// from want and restores it to want if so (issue #2702 part 2). A worktree matching its pre-turn baseline is left
// untouched, preserving files created by repository setup scripts before the Dispatch started.
//
// Inferred from t3code's turn-boundary snapshot/restore (GitVcsDriver.ts:2270-2475) and CI runners' clean-checkout
// reset (actions/checkout git-directory-helper.ts:88-105, Buildkite checkout_attempt.go:196-204): enforcing this on
// the node guarantees no linked-worktree checkout (such as `cp -a` + `git checkout` in a scratch copy), stray edit,
// or hidden index flag leaves a reviewer's worktree mutated across any runtime.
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

	curStatus, err := readWorktreeStatus(ctx, "git", path)
	if err != nil {
		return ReadOnlyRestore{}, fmt.Errorf("checking read-only worktree status: %w", err)
	}

	headDrifted := cur.Branch != want.Branch || cur.HeadOID != want.HeadOID
	statusDrifted := curStatus.StatusRaw != want.StatusRaw || !slices.Equal(curStatus.IndexFlags, want.IndexFlags)
	treeDrifted := false
	if !headDrifted && !statusDrifted && want.TreeOID != "" {
		curTreeOID, treeErr := captureWorkingTreeOID(ctx, path, cur.HeadOID)
		if treeErr != nil || curTreeOID != want.TreeOID {
			treeDrifted = true
		}
	}

	dirty := countDriftedEntries(want, curStatus, treeDrifted)
	res := ReadOnlyRestore{
		BranchBefore: want.Branch,
		BranchAfter:  cur.Branch,
		HeadBefore:   want.HeadOID,
		HeadAfter:    cur.HeadOID,
		DirtyEntries: dirty,
	}

	if !headDrifted && !statusDrifted && !treeDrifted {
		return res, nil
	}

	// Keep the current index intact during checkout so Git still knows which tracked files (including PR-only
	// files ignored on the base branch) to remove when switching back to want.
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

	// If hidden index flags (assume-unchanged / skip-worktree) were present, clear the index only after the first
	// checkout has removed PR-only tracked files, then re-checkout so no hidden flags or tracked edits survive.
	if len(curStatus.IndexFlags) > 0 {
		if _, err := runCheckpointGit(ctx, path, []string{"LC_ALL=C"}, "read-tree", "--empty"); err != nil {
			return res, fmt.Errorf("clearing read-only worktree index: %w", err)
		}
		if _, err := runCheckpointGit(ctx, path, []string{"LC_ALL=C"}, checkoutArgs...); err != nil {
			return res, fmt.Errorf("restoring read-only worktree after clearing index flags: %w", err)
		}
	}

	if want.TreeOID != "" {
		tracked, err := runCheckpointGit(ctx, path, nil,
			"ls-files", "--cached", "--with-tree="+want.TreeOID, "-z", "--", ".")
		if err != nil {
			return res, fmt.Errorf("listing pre-turn baseline files: %w", err)
		}
		if len(tracked) > 0 {
			restoreArgs := append(append([]string{}, checkpointLongPaths...),
				"restore", "--source", want.TreeOID, "--worktree", "--staged", "--ignore-skip-worktree-bits", "--", ".")
			if _, err := runCheckpointGit(ctx, path, []string{"LC_ALL=C"}, restoreArgs...); err != nil {
				return res, fmt.Errorf("restoring pre-turn worktree baseline: %w", err)
			}
		}
		if err := cleanUntrackedReadOnly(ctx, path); err != nil {
			_ = resetCheckpointIndex(ctx, path)
			return res, err
		}
		if err := resetCheckpointIndex(ctx, path); err != nil {
			return res, err
		}
	} else if err := cleanUntrackedReadOnly(ctx, path); err != nil {
		return res, err
	}

	res.Restored = true
	return res, nil
}

// AttachHead puts a worktree whose HEAD is detached back on branch, and says whether it did. It needs no pre-turn
// snapshot, so it discards no file's content: a checkout that would overwrite a change moves HEAD and the index alone,
// which leaves the files as they are (what a checkout in a copy of the worktree leaves: the files are still the
// branch's, so the worktree is clean again).
func (m Maker) AttachHead(ctx context.Context, path, branch string) (bool, error) {
	unlock, err := m.lockWorktree(ctx, path)
	if err != nil {
		return false, err
	}
	defer unlock()

	current, err := readSymbolicBranch(ctx, path)
	if err != nil || current != "" {
		return false, err
	}

	ref := "refs/heads/" + branch
	oid, err := resolveCommitRef(ctx, path, ref)
	if err != nil {
		return false, err
	}
	if oid == "" {
		return false, fmt.Errorf("the branch %s is not there to attach HEAD to", branch)
	}

	// Git overwrites ignored files on checkout unless told not to.
	checkout := append(append([]string{}, checkpointLongPaths...),
		"checkout", "--quiet", "--no-overwrite-ignore", branch, "--")
	if _, err := runCheckpointGit(ctx, path, []string{"LC_ALL=C"}, checkout...); err == nil {
		return true, nil
	}

	if _, err := runCheckpointGit(ctx, path, []string{"LC_ALL=C"}, "symbolic-ref", "HEAD", ref); err != nil {
		return false, fmt.Errorf("attaching HEAD to %s: %w", branch, err)
	}
	if _, err := runCheckpointGit(ctx, path, []string{"LC_ALL=C"}, "reset", "--quiet"); err != nil {
		return true, fmt.Errorf("resetting the index to %s: %w", branch, err)
	}

	return true, nil
}

// cleanUntrackedReadOnly removes untracked files, directories, and nested git repositories; it repeats up to
// maxCleanPasses because removing an untracked .gitignore can unmask more files.
func cleanUntrackedReadOnly(ctx context.Context, path string) error {
	cleanArgs := append(append([]string{}, checkpointLongPaths...), "clean", "-ffd", "--", ".")
	for pass := range maxCleanPasses {
		cleanOut, err := runCheckpointGit(ctx, path, []string{"LC_ALL=C"}, cleanArgs...)
		if err != nil {
			return fmt.Errorf("cleaning untracked files in read-only worktree: %w", err)
		}
		if !hasLinePrefix(string(cleanOut), "Removing ") {
			break
		}
		if pass == maxCleanPasses-1 {
			dryArgs := append(append([]string{}, checkpointLongPaths...), "clean", "-ffdn", "--", ".")
			remaining, dryErr := runCheckpointGit(ctx, path, []string{"LC_ALL=C"}, dryArgs...)
			if dryErr != nil {
				return fmt.Errorf("checking remaining untracked files in read-only worktree: %w", dryErr)
			}
			if hasLinePrefix(string(remaining), "Would remove ") {
				return errors.New("could not clean read-only worktree: untracked files remain")
			}
		}
	}
	return nil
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

func countDriftedEntries(want HeadState, cur worktreeStatus, treeDrifted bool) int {
	diff := countSliceDiff(parsePorcelainV1Z(want.StatusRaw), parsePorcelainV1Z(cur.StatusRaw)) +
		countSliceDiff(want.IndexFlags, cur.IndexFlags)
	if diff == 0 && treeDrifted {
		return 1
	}
	return diff
}

func parsePorcelainV1Z(raw string) []string {
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, "\x00")
	var records []string
	for i := 0; i < len(parts); i++ {
		entry := parts[i]
		if entry == "" {
			continue
		}
		if len(entry) >= 2 && (entry[0] == 'R' || entry[0] == 'C') && i+1 < len(parts) {
			records = append(records, entry+"\x00"+parts[i+1])
			i++
			continue
		}
		records = append(records, entry)
	}
	return records
}

func countSliceDiff(want, cur []string) int {
	if len(want) == 0 {
		return len(cur)
	}
	counts := make(map[string]int, len(want)+len(cur))
	for _, s := range want {
		counts[s]--
	}
	for _, s := range cur {
		counts[s]++
	}
	diff := 0
	for _, n := range counts {
		if n < 0 {
			diff -= n
		} else {
			diff += n
		}
	}
	return diff
}
