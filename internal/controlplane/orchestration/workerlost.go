package orchestration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// WorkerLostAlert is the owner's notice that a Dispatch's worker lost its shim while live processes of its verified
// scope remain and its stop is not proven (issue #2576). It says where the worker is and how many processes are left,
// so the owner can end the stop with the verified-scope kill of issue #1705. Nothing else acts on it: the Dispatch is
// not ended, failed or retried, and a later heartbeat or a control-plane restart does not tell him again.
type WorkerLostAlert struct {
	NodeID string
	// Node is the node's name.
	Node       string
	DispatchID string
	TaskID     string
	// Task is the first line of the Task's spec, so the owner knows which work the lost worker held.
	Task      string
	Processes int
}

// WithWorkerLost sets how the owner is told of a lost worker (issue #2576).
func (s *Service) WithWorkerLost(tell func(context.Context, WorkerLostAlert)) *Service {
	s.workerLost = tell

	return s
}

// tellWorkerLost tells the owner of a lost worker, once its transaction committed; an empty alert is nothing to tell.
func (s *Service) tellWorkerLost(ctx context.Context, a WorkerLostAlert) {
	if a.DispatchID != "" && s.workerLost != nil {
		s.workerLost(ctx, a)
	}
}

// recordWorkerLost keeps what a heartbeat says of a lost worker (issue #2576): the state with the scope's live count,
// refreshed while it lasts, and whether this beat is the first to tell the owner of it. A beat that no longer says so
// clears the state, as a proven stop does on the node. Nothing ends here.
func recordWorkerLost(ctx context.Context, q *store.Queries, now int64, d store.Dispatch, call NodeCall) (
	WorkerLostAlert, bool, error,
) {
	if !call.WorkerLost {
		if !d.WorkerLostAt.Valid {
			return WorkerLostAlert{}, false, nil
		}

		if _, err := q.ClearWorkerLost(ctx, store.ClearWorkerLostParams{Now: now, ID: d.ID, Epoch: d.Epoch}); err != nil {
			return WorkerLostAlert{}, false, fmt.Errorf("clearing the lost worker of %s: %w", d.ID, err)
		}

		return WorkerLostAlert{}, false, nil
	}

	processes := sql.NullInt64{Int64: int64(max(call.WorkerLostProcesses, 0)), Valid: true}
	if _, err := q.MarkWorkerLost(ctx, store.MarkWorkerLostParams{
		Now: now, Processes: processes, ID: d.ID, Epoch: d.Epoch,
	}); err != nil {
		return WorkerLostAlert{}, false, fmt.Errorf("recording the lost worker of %s: %w", d.ID, err)
	}

	n, err := q.LatchWorkerLostAlert(ctx, store.LatchWorkerLostAlertParams{Now: now, ID: d.ID, Epoch: d.Epoch})
	if err != nil {
		return WorkerLostAlert{}, false, fmt.Errorf("latching the lost-worker notice of %s: %w", d.ID, err)
	}

	if n != 1 {
		return WorkerLostAlert{}, false, nil
	}

	nodes, err := q.GetNode(ctx, d.NodeID)
	if err != nil {
		return WorkerLostAlert{}, false, fmt.Errorf("reading node %s: %w", d.NodeID, err)
	}

	task, err := q.GetTask(ctx, d.TaskID)
	if errors.Is(err, sql.ErrNoRows) {
		return WorkerLostAlert{
			NodeID: d.NodeID, Node: nodes.Name, DispatchID: d.ID, TaskID: d.TaskID, Processes: call.WorkerLostProcesses,
		}, true, nil
	}

	if err != nil {
		return WorkerLostAlert{}, false, fmt.Errorf("reading task %s: %w", d.TaskID, err)
	}

	return WorkerLostAlert{
		NodeID: d.NodeID, Node: nodes.Name, DispatchID: d.ID, TaskID: d.TaskID,
		Task: firstLine(task.Spec), Processes: call.WorkerLostProcesses,
	}, true, nil
}

// firstLine is the Task's first line of spec, whole.
func firstLine(s string) string {
	for i, r := range s {
		if r == '\n' {
			return s[:i]
		}
	}

	return s
}
