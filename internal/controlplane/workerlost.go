package controlplane

import (
	"context"
	"log/slog"
	"strconv"

	"github.com/kl3inIT/hypomnema/internal/controlplane/alerting"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// tellWorkerLost tells the owner that a Dispatch's worker lost its shim while live processes of its cgroup scope
// remain and its stop is not proven (issue #2576), once per Dispatch through the same path as the node's other alerts:
// a line in the main Bot's main chat and a card through that Bot's Lark Channels. It never asks anyone to end the
// Dispatch: only a proven stop may, by the scope emptying or the owner's verified-scope kill of issue #1705.
func tellWorkerLost(chats diskAlertChats, owner alerting.Owner, logger *slog.Logger,
) func(ctx context.Context, a orchestration.WorkerLostAlert) {
	notifier := alerting.NewOwnerNotifier(botMainChats{chats}, owner, orchestration.DefaultBotID, logger)

	return func(ctx context.Context, a orchestration.WorkerLostAlert) {
		title, text := workerLostText(a)
		logger.WarnContext(ctx, title, slog.String("event", "controlplane.worker_lost"),
			slog.String("node_id", a.NodeID), slog.String("dispatch_id", a.DispatchID), slog.Int("processes", a.Processes))

		notifier.Notify(ctx, title, text, "the main chat was not told of a lost worker",
			"controlplane.worker_lost_failed")
	}
}

// queueWorkerLost runs tell off the heartbeat that found the lost worker, as a node's marks are told (issue #2621): a
// slow main chat or Lark call does not hold the node's heartbeat.
func queueWorkerLost(tell func(context.Context, orchestration.WorkerLostAlert),
) func(context.Context, orchestration.WorkerLostAlert) {
	return queueByNode(func(a orchestration.WorkerLostAlert) string { return a.NodeID }, tell)
}

func workerLostText(a orchestration.WorkerLostAlert) (title, text string) {
	task := a.TaskID
	if a.Task != "" {
		task = a.Task + " (" + a.TaskID + ")"
	}

	return "A worker is lost, and its stop is not proven", "Node " + a.Node + " lost the shim of a worker of Task " +
		task + " (Dispatch " + a.DispatchID + ") while " + strconv.Itoa(a.Processes) + " processes of its cgroup scope are " +
		"still alive. The Dispatch is not ended, failed or retried: its stop happens only when the scope is proven " +
		"empty. Kill the verified scope on that node with `hypomnema-node cleanup kill-scope --yes " +
		a.DispatchID + "`."
}
