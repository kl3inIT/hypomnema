package runner

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/kl3inIT/hypomnema/internal/node/worktree"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

const (
	readOnlyHeadFile       = "readonly-head.json"
	readOnlyRestoreTimeout = 30 * time.Second
)

// preservesReadOnlyWorktree reports whether a Dispatch must leave its Git worktree unchanged
// (role-routed read-only roles, any reviewer profile, or a fork's read-only review; issue #2702 part 2).
func preservesReadOnlyWorktree(o nodeproto.Offer) bool {
	return o.Repo != "" && o.Worktree != "" && filepath.IsAbs(o.Worktree) &&
		(isReadOnlyOffer(o) || nodeproto.IsReviewerProfile(o.Profile) || o.ReadOnly)
}

// recordReadOnlyHead persists the worktree's pre-turn branch and HEAD OID in the Dispatch's run directory so
// restoreReadOnlyWorktree can verify and restore it after exit, even across a daemon restart and adoption.
func (s *Supervisor) recordReadOnlyHead(ctx context.Context, dir, dispatchID string, o nodeproto.Offer) {
	if !preservesReadOnlyWorktree(o) {
		return
	}

	snapCtx, cancel := context.WithTimeout(ctx, checkpointCaptureTimeout)
	defer cancel()

	head, err := s.Worktrees.SnapshotHead(snapCtx, o.Worktree)
	if err != nil {
		if s.Logger != nil {
			s.Logger.WarnContext(ctx, "recording pre-turn read-only worktree head failed",
				slog.String("event", "node.readonly_head_snapshot_failed"),
				slog.String("dispatch_id", dispatchID),
				slog.String("profile", o.Profile),
				slog.String("error", err.Error()))
		}
		return
	}

	raw, err := json.Marshal(head)
	if err != nil {
		return
	}
	if err := os.WriteFile(filepath.Join(dir, readOnlyHeadFile), raw, 0o600); err != nil && s.Logger != nil {
		s.Logger.WarnContext(ctx, "writing pre-turn read-only worktree head failed",
			slog.String("event", "node.readonly_head_snapshot_failed"),
			slog.String("dispatch_id", dispatchID),
			slog.String("profile", o.Profile),
			slog.String("error", err.Error()))
	}
}

// attachReadOnlyHead puts a read-only worktree left on a detached HEAD back on its Task's branch, when no pre-turn
// snapshot can restore it (issue #2988). Best-effort: a failure is a warning and fails no Dispatch.
func (s *Supervisor) attachReadOnlyHead(ctx context.Context, dispatchID string, o nodeproto.Offer) {
	if !preservesReadOnlyWorktree(o) {
		return
	}

	attachCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), readOnlyRestoreTimeout)
	defer cancel()

	attached, err := s.Worktrees.AttachHead(attachCtx, o.Worktree, worktree.Branch(o.TaskID))
	if s.Logger == nil {
		return
	}
	if err != nil {
		s.Logger.WarnContext(ctx, "attaching a detached read-only worktree to its branch failed",
			slog.String("event", "node.readonly_worktree_attach_failed"),
			slog.String("dispatch_id", dispatchID),
			slog.String("profile", o.Profile),
			slog.String("error", err.Error()))
	}
	if attached {
		s.Logger.WarnContext(ctx, "attached a detached read-only worktree to its branch",
			slog.String("event", "node.readonly_worktree_attached"),
			slog.String("dispatch_id", dispatchID),
			slog.String("profile", o.Profile))
	}
}

// restoreReadOnlyWorktree checks a read-only Dispatch's worktree after exit and restores HEAD, index, and working
// tree to the recorded pre-turn state whenever anything drifted (issue #2702 part 2). Without that state, or when the
// restore fails, only a detached HEAD is attached again.
func (s *Supervisor) restoreReadOnlyWorktree(ctx context.Context, w *Worker) {
	if !preservesReadOnlyWorktree(w.offer) || w.dir == "" {
		return
	}

	raw, err := os.ReadFile(filepath.Join(w.dir, readOnlyHeadFile))
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) && s.Logger != nil {
			s.Logger.WarnContext(ctx, "reading pre-turn read-only worktree head failed",
				slog.String("event", "node.readonly_worktree_restore_failed"),
				slog.String("dispatch_id", w.id),
				slog.String("profile", w.offer.Profile),
				slog.String("error", err.Error()))
		}
		s.attachReadOnlyHead(ctx, w.id, w.offer)
		return
	}

	var want worktree.HeadState
	if err := json.Unmarshal(raw, &want); err != nil || want.HeadOID == "" {
		s.attachReadOnlyHead(ctx, w.id, w.offer)
		return
	}

	restoreCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), readOnlyRestoreTimeout)
	defer cancel()

	res, err := s.Worktrees.VerifyAndRestoreReadOnly(restoreCtx, w.offer.Worktree, want)
	if err != nil {
		if s.Logger != nil {
			s.Logger.WarnContext(ctx, "restoring read-only worktree failed",
				slog.String("event", "node.readonly_worktree_restore_failed"),
				slog.String("dispatch_id", w.id),
				slog.String("profile", w.offer.Profile),
				slog.String("error", err.Error()))
		}
		s.attachReadOnlyHead(ctx, w.id, w.offer)
		return
	}

	if res.Restored && s.Logger != nil {
		s.Logger.WarnContext(ctx, "restored mutated read-only worktree to pre-turn state",
			slog.String("event", "node.readonly_worktree_restored"),
			slog.String("dispatch_id", w.id),
			slog.String("profile", w.offer.Profile),
			slog.String("branch_before", res.BranchBefore),
			slog.String("branch_after", res.BranchAfter),
			slog.String("head_before", res.HeadBefore),
			slog.String("head_after", res.HeadAfter),
			slog.Int("dirty_entries", res.DirtyEntries))
	}
}
