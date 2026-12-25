package orchestration

import (
	"context"
	"fmt"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// A cancel asked on a node that is silent ends by itself (issue #2929; owner, 2026-12-25): its Dispatch, unknown or
// stop_unknown, ends canceled once this control plane observed SilentCancelAfter of silence. That confirms no stop; no
// other worker starts for a canceled Task, so only the record is at stake. It has no switch and asks nothing of the
// node, and the hold on hand-overs does not count for it.

const (
	// summarySilentCancel: the node was silent for SilentCancelAfter with a cancel pending.
	summarySilentCancel = "Canceled, stop not confirmed: the node stayed silent, and its worker may still run " +
		"(node_silence_cancel)."
	// summaryMissingCanceled: a cancel was pending, and the node came back without the Dispatch it was to stop.
	summaryMissingCanceled = "Canceled, stop not confirmed: the node reconnected without this Dispatch " +
		"(local_process_missing_after_node_reconnect)."
)

// cancelDeadlinePassed reports whether a cancel of the node's unknown or stop_unknown Dispatch ends now.
func (s *Service) cancelDeadlinePassed(nodeID string) bool {
	return s.silent.silence(nodeID) >= SilentCancelAfter
}

// dueSilentCancels are the Dispatches whose pending cancel ends now.
func (s *Service) dueSilentCancels(ctx context.Context, q *store.Queries) ([]string, error) {
	pending, err := q.ListUnknownUnderCancel(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the unknown dispatches under a cancel: %w", err)
	}

	var due []string

	for _, d := range pending {
		if s.cancelDeadlinePassed(d.NodeID) {
			due = append(due, d.ID)
		}
	}

	return due, nil
}

// reapSilentCancels ends them with the writer. A node may be heard at any time, as hear does not wait for the writer, so
// its silence is tested again right before each settle.
func (s *Service) reapSilentCancels(ctx context.Context, q *store.Queries, now int64, out *Reaped) error {
	due, err := s.dueSilentCancels(ctx, q)
	if err != nil {
		return err
	}

	for _, id := range due {
		d, err := q.GetDispatch(ctx, id)
		if err != nil {
			return notFound(err, "dispatch", id)
		}

		if !s.cancelDeadlinePassed(d.NodeID) {
			continue
		}

		if err := s.settleUnconfirmed(ctx, q, now, d, summarySilentCancel); err != nil {
			return err
		}

		out.Canceled = append(out.Canceled, id)
	}

	return nil
}

// settleUnconfirmed ends a Dispatch under a pending cancel whose stop nobody confirmed. Its stop_reason still holds who
// asked first and why.
func (s *Service) settleUnconfirmed(ctx context.Context, q *store.Queries, now int64, d store.Dispatch,
	summary string,
) error {
	return s.settle(ctx, q, now, d, DispatchCanceled, FailureNone, &Result{Summary: summary}, nil, false)
}
