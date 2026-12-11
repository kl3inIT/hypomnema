package controlplane

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

	"github.com/kl3inIT/hypomnema/internal/controlplane/alerting"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// maxMarkError bounds the last failed start's words in the line the owner is told.
const maxMarkError = 300

// tellNodeMark tells the owner that a node was marked unavailable because workers failed to start on it, or that the
// mark cleared (issue #2261): a line in the main Bot's main chat and a card through that Bot's Lark Channels, as
// tellDiskAlert tells him a node is out of disk, and as Nomad records "Node marked as ineligible for scheduling"
// (nomad/node_endpoint.go:47). The error was masked when the node reported it (orchestration's maskResult).
func tellNodeMark(chats diskAlertChats, owner alerting.Owner, logger *slog.Logger,
) func(ctx context.Context, m orchestration.NodeMark) {
	notifier := alerting.NewOwnerNotifier(botMainChats{chats}, owner, orchestration.DefaultBotID, logger)

	return func(ctx context.Context, m orchestration.NodeMark) {
		title, text := nodeMarkText(m)
		logger.WarnContext(ctx, title, slog.String("event", "controlplane.node_mark"),
			slog.String("node_id", m.NodeID), slog.Bool("cleared", m.Cleared), slog.String("by", m.By))

		notifier.Notify(ctx, title, text, "the main chat was not told of a node's failed starts",
			"controlplane.node_mark_failed")
	}
}

func nodeMarkText(m orchestration.NodeMark) (title, text string) {
	if m.Cleared {
		how := map[string]string{
			orchestration.ClearedByHello:  "it connected again",
			orchestration.ClearedByResume: "you resumed it",
			orchestration.ClearedByStart:  "a worker started on it",
		}[m.By]

		return "A node takes work again", fmt.Sprintf("Node %s takes new work again: %s.", m.Node, how)
	}

	last := []rune(m.LastError)
	if len(last) > maxMarkError {
		last = append(last[:maxMarkError], '…')
	}

	return "A node's workers fail to start", fmt.Sprintf("Workers failed to start on node %s for %d Tasks in a row, "+
		"and each of them then started on another node: it takes no new work. The last error: %s. Repair the node "+
		"(run its install command again); its next connection, or hypomnema nodes resume %s, lets it take work again.",
		m.Node, m.Tasks, string(last), m.Node)
}

// queueNodeMarks runs tell off the caller's path while keeping one node's notices in the order they were raised,
// so a mark and its clearing told moments apart reach the owner in order (issue #2374).
func queueNodeMarks(tell func(context.Context, orchestration.NodeMark),
) func(context.Context, orchestration.NodeMark) {
	return queueByNode(func(m orchestration.NodeMark) string { return m.NodeID }, tell)
}

// queueByNode runs tell off the caller's path, past the end of the caller's context, one node's notices at a time
// and in the order they were raised; another node's do not wait behind them.
func queueByNode[T any](nodeOf func(T) string, tell func(context.Context, T)) func(context.Context, T) {
	var (
		mu     sync.Mutex
		queued = map[string][]T{}
	)

	drain := func(ctx context.Context, nodeID string) {
		for {
			mu.Lock()
			q := queued[nodeID]
			if len(q) == 0 {
				delete(queued, nodeID)
				mu.Unlock()

				return
			}
			next := q[0]
			mu.Unlock()

			tell(ctx, next)

			mu.Lock()
			rest := queued[nodeID][1:]
			if len(rest) == 0 {
				delete(queued, nodeID)
				mu.Unlock()

				return
			}
			queued[nodeID] = rest
			mu.Unlock()
		}
	}

	return func(ctx context.Context, v T) {
		nodeID := nodeOf(v)
		mu.Lock()
		wasEmpty := len(queued[nodeID]) == 0
		queued[nodeID] = append(queued[nodeID], v)
		mu.Unlock()

		if wasEmpty {
			go drain(context.WithoutCancel(ctx), nodeID)
		}
	}
}
