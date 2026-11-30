package orchestration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

func (s *Service) CheckWorktreeCleanup(ctx context.Context, nodeID string, paths []nodeproto.WorktreePath) (
	[]nodeproto.CleanupWorktree, error,
) {
	approved, _, err := s.CheckWorktreeCleanupWithProtection(ctx, nodeID, paths)
	return approved, err
}

func (s *Service) CheckWorktreeCleanupWithProtection(ctx context.Context, nodeID string,
	paths []nodeproto.WorktreePath,
) (
	[]nodeproto.CleanupWorktree, []string, error,
) {
	return s.CheckWorktreeCleanupFor(ctx, nodeID, nodeproto.CleanupCheck{Paths: paths})
}

// CheckWorktreeCleanupFor says which of a node's worktrees may go, and which paths stay protected. A finished or
// canceled Run's worktree may go once each of its Dispatches settled. An open Run's may go only for a node that
// says it applies the open-Run rule (check.OpenRuns), only once its Task's pull request merged, and only at the
// head it merged at, which the node compares with the worktree's HEAD (issue #1472, section 1). Every other open
// Run's worktree that the node asked about comes back with the reason it is kept.
func (s *Service) CheckWorktreeCleanupFor(ctx context.Context, nodeID string, check nodeproto.CleanupCheck) (
	[]nodeproto.CleanupWorktree, []string, error,
) {
	paths := check.Paths
	if len(paths) > nodeproto.CleanupBatchSize {
		return nil, nil, fmt.Errorf("%w: cleanup batch is too large", ErrInvalid)
	}

	q := s.read()
	node, err := q.GetNode(ctx, nodeID)
	if err != nil {
		return nil, nil, notFound(err, "node", nodeID)
	}

	if !path.IsAbs(node.WorktreeRoot.String) || NodeStatus(node.Status) == NodeDeleted {
		return nil, nil, nil
	}

	var out []nodeproto.CleanupWorktree
	var opened []string // open Runs' worktrees this answer lets go: no longer protected in it
	for _, candidate := range paths {
		if !platform.IsID("run", candidate.RunID) || !platform.IsID("tsk", candidate.TaskID) ||
			candidate.Path != path.Join(node.WorktreeRoot.String, candidate.RunID, candidate.TaskID) {
			continue
		}

		rows, err := q.WorktreeDispatches(ctx, store.WorktreeDispatchesParams{NodeID: nodeID, Worktree: candidate.Path})
		if err != nil {
			return nil, nil, err
		}

		if len(rows) == 0 || slices.ContainsFunc(rows, func(row store.WorktreeDispatchesRow) bool {
			return row.TaskID != candidate.TaskID || row.RunID != candidate.RunID
		}) {
			continue
		}

		approved := nodeproto.CleanupWorktree{WorktreePath: candidate, HasRepo: rows[0].Repo.String != ""}
		for _, row := range rows {
			approved.Dispatches = append(approved.Dispatches, row.ID)
			if row.AcceptedAt.Valid && row.DeclinedLowDisk == 0 {
				approved.Accepted = append(approved.Accepted, row.ID)
			}
		}
		settled := !slices.ContainsFunc(rows, func(row store.WorktreeDispatchesRow) bool {
			return !row.SettledAt.Valid || !DispatchStatus(row.Status).settled()
		})

		switch RunStatus(rows[0].RunStatus) {
		case RunFinished, RunCanceled:
			if settled && len(approved.Accepted) > 0 {
				out = append(out, approved)
			}
		case RunOpen:
			if !check.OpenRuns {
				continue
			}
			keep := nodeproto.KeepInUse
			if settled && len(approved.Accepted) > 0 {
				approved.MergedHead, keep, err = mergedHeadOf(ctx, q, candidate.TaskID, approved.HasRepo)
				if err != nil {
					return nil, nil, err
				}
			}
			if keep != "" {
				approved = nodeproto.CleanupWorktree{WorktreePath: candidate, Keep: keep}
			} else {
				opened = append(opened, candidate.Path)
			}
			out = append(out, approved)
		}
	}

	protected, err := q.ProtectedWorktrees(ctx, nodeID)
	protected = slices.DeleteFunc(protected, func(p string) bool { return slices.Contains(opened, p) })
	if len(protected) == 0 {
		protected = []string{}
	}
	return out, protected, err
}

// mergedHeadOf is the head an open Run's Task's pull request merged at, or why its worktree is kept: the pull
// request of the Task's last Dispatch, as the control plane settled it (pullrequests.go), must say merged with a
// full commit id. Anything else, or anything not known, keeps it (owner, 2026-11-30; t3code requires the merged
// head for squash and rebase merges, apps/server/src/storageCleanup.ts:299-317).
func mergedHeadOf(ctx context.Context, q *store.Queries, taskID string, hasRepo bool) (string, string, error) {
	task, err := q.GetTask(ctx, taskID)
	if err != nil {
		return "", "", notFound(err, "task", taskID)
	}
	if !hasRepo || TaskStatus(task.Status) != TaskSucceeded || reviewerProfile(task.Profile) {
		return "", nodeproto.KeepUnknown, nil
	}
	last, err := q.LastDispatchOfTask(ctx, taskID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nodeproto.KeepUnknown, nil
	}
	if err != nil {
		return "", "", fmt.Errorf("reading the last dispatch of task %s: %w", taskID, err)
	}
	outcomes, err := q.PullRequestOutcomesOf(ctx, store.PullRequestOutcomesOfParams{
		TaskID: nullString(taskID), DispatchID: nullString(last.ID),
	})
	if err != nil {
		return "", "", fmt.Errorf("reading what task %s's pull request did: %w", taskID, err)
	}
	switch {
	case len(outcomes) == 1 && PullRequestOutcome(outcomes[0].State) == PullRequestMerged:
		if !nodeproto.ValidCommit(outcomes[0].Head) {
			return "", nodeproto.KeepUnknown, nil
		}
		return outcomes[0].Head, "", nil
	case len(outcomes) == 1 && slices.Contains([]PullRequestOutcome{PullRequestClosed, PullRequestConflict,
		PullRequestFailed}, PullRequestOutcome(outcomes[0].State)):
		return "", nodeproto.KeepUnmerged, nil
	case len(outcomes) > 0:
		return "", nodeproto.KeepUnknown, nil
	}
	lookup, err := q.PullRequestLookupOf(ctx, last.ID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", nodeproto.KeepUnknown, nil
	case err != nil:
		return "", "", fmt.Errorf("reading the pull request found for task %s: %w", taskID, err)
	case lookup.Url != "":
		// Found and not settled: still open when it was last read.
		return "", nodeproto.KeepUnmerged, nil
	}
	return "", nodeproto.KeepUnknown, nil
}

func checkManagedWorktree(root, worktree, runID, taskID string) error {
	if !path.IsAbs(root) {
		return nil
	}

	root = path.Clean(root)
	prefix := strings.TrimRight(root, "/") + "/"
	clean := path.Clean(worktree)
	rel, inside := strings.CutPrefix(clean, prefix)
	runDir, _, _ := strings.Cut(rel, "/")
	if clean == root || (inside && platform.IsID("run", runDir) && worktree != path.Join(root, runID, taskID)) {
		return fmt.Errorf("%w: a managed worktree must belong to its Run and Task", ErrInvalid)
	}

	return nil
}
