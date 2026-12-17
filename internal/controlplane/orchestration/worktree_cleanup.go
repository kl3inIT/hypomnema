package orchestration

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// WorktreeCleanup is the control plane's decision for a node's worktree cleanup batch: Approved lists worktrees
// safe to remove once the node proves their Dispatches stopped, Kept gives the real reason for every unapproved
// candidate, and Protected lists worktrees that must not be touched by any cleanup pass.
type WorktreeCleanup struct {
	Approved  []nodeproto.CleanupWorktree
	Kept      []nodeproto.KeptWorktree
	Protected []string
}

func (s *Service) CheckWorktreeCleanupWithProtection(ctx context.Context, nodeID string,
	paths []nodeproto.WorktreePath,
) (WorktreeCleanup, error) {
	if len(paths) > nodeproto.CleanupBatchSize {
		return WorktreeCleanup{}, fmt.Errorf("%w: cleanup batch is too large", ErrInvalid)
	}

	q := s.read()
	node, err := q.GetNode(ctx, nodeID)
	if err != nil {
		return WorktreeCleanup{}, notFound(err, "node", nodeID)
	}

	if !path.IsAbs(node.WorktreeRoot.String) || NodeStatus(node.Status) == NodeDeleted {
		return WorktreeCleanup{}, nil
	}

	var res WorktreeCleanup
	for _, candidate := range paths {
		if !platform.IsID("run", candidate.RunID) || !platform.IsID("tsk", candidate.TaskID) ||
			candidate.Path != path.Join(node.WorktreeRoot.String, candidate.RunID, candidate.TaskID) {
			res.Kept = append(res.Kept, nodeproto.KeptWorktree{
				WorktreePath: candidate, Reason: nodeproto.KeepPathMismatch,
			})
			continue
		}

		rows, err := q.WorktreeDispatches(ctx, store.WorktreeDispatchesParams{NodeID: nodeID, Worktree: candidate.Path})
		if err != nil {
			return WorktreeCleanup{}, err
		}

		if len(rows) == 0 {
			// A machine re-registered under a new node ID keeps its earlier worktrees on disk; approve only when
			// every Conversation for that exact path belongs to a deleted node with the same worktree root.
			allRows, err := q.WorktreeDispatchesByPath(ctx, candidate.Path)
			if err != nil {
				return WorktreeCleanup{}, err
			}
			if len(allRows) == 0 {
				res.Kept = append(res.Kept, nodeproto.KeptWorktree{
					WorktreePath: candidate, Reason: nodeproto.KeepNoRecord,
				})
				continue
			}
			if slices.ContainsFunc(allRows, func(row store.WorktreeDispatchesByPathRow) bool {
				return NodeStatus(row.NodeStatus) != NodeDeleted ||
					!row.NodeWorktreeRoot.Valid ||
					row.NodeWorktreeRoot.String != node.WorktreeRoot.String
			}) {
				res.Kept = append(res.Kept, nodeproto.KeptWorktree{
					WorktreePath: candidate, Reason: nodeproto.KeepOtherNode,
				})
				continue
			}
			rows = make([]store.WorktreeDispatchesRow, len(allRows))
			for i, r := range allRows {
				rows[i] = store.WorktreeDispatchesRow{
					ID:              r.ID,
					Status:          r.Status,
					AcceptedAt:      r.AcceptedAt,
					SettledAt:       r.SettledAt,
					DeclinedLowDisk: r.DeclinedLowDisk,
					TaskID:          r.TaskID,
					TaskStatus:      r.TaskStatus,
					RunID:           r.RunID,
					RunStatus:       r.RunStatus,
					RunFinishedAt:   r.RunFinishedAt,
					Repo:            r.Repo,
				}
			}
		}

		approved, keepReason := evaluateWorktreeCleanup(candidate, rows)
		if keepReason != "" {
			res.Kept = append(res.Kept, nodeproto.KeptWorktree{WorktreePath: candidate, Reason: keepReason})
			continue
		}
		res.Approved = append(res.Approved, approved)
	}

	protected, err := q.ProtectedWorktrees(ctx, store.ProtectedWorktreesParams{
		NodeID: nodeID, WorktreeRoot: node.WorktreeRoot,
	})
	if len(protected) == 0 {
		protected = []string{}
	}
	res.Protected = protected
	return res, err
}

func evaluateWorktreeCleanup(candidate nodeproto.WorktreePath, rows []store.WorktreeDispatchesRow,
) (nodeproto.CleanupWorktree, string) {
	if slices.ContainsFunc(rows, func(row store.WorktreeDispatchesRow) bool {
		return row.TaskID != candidate.TaskID || row.RunID != candidate.RunID
	}) {
		return nodeproto.CleanupWorktree{}, nodeproto.KeepPathMismatch
	}
	if slices.ContainsFunc(rows, func(row store.WorktreeDispatchesRow) bool {
		return RunStatus(row.RunStatus) != RunFinished && RunStatus(row.RunStatus) != RunCanceled
	}) {
		return nodeproto.CleanupWorktree{}, nodeproto.KeepOpenRun
	}
	if slices.ContainsFunc(rows, func(row store.WorktreeDispatchesRow) bool {
		return !row.SettledAt.Valid || !DispatchStatus(row.Status).settled()
	}) {
		return nodeproto.CleanupWorktree{}, nodeproto.KeepDispatchNotSettled
	}

	approved := nodeproto.CleanupWorktree{WorktreePath: candidate, HasRepo: rows[0].Repo.String != ""}
	if TaskStatus(rows[0].TaskStatus).terminal() && rows[0].RunFinishedAt.Valid {
		approved.TaskEnded, approved.RunEndedAt = rows[0].TaskStatus, rows[0].RunFinishedAt.Int64
	}
	for _, row := range rows {
		approved.Dispatches = append(approved.Dispatches, row.ID)
		if row.AcceptedAt.Valid && row.DeclinedLowDisk == 0 {
			approved.Accepted = append(approved.Accepted, row.ID)
		}
	}
	if len(approved.Accepted) == 0 {
		return nodeproto.CleanupWorktree{}, nodeproto.KeepNotAccepted
	}
	return approved, ""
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
