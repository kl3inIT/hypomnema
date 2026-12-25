package runner

import (
	"context"

	"github.com/kl3inIT/hypomnema/internal/node/memlimit"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
)

// WorkerLost says the Dispatch's worker lost its shim while live processes remain in its verified scope and its stop
// is not proven (issue #2576): the board's "worker lost, stop not proven" state, named after Buildkite's agent
// StateLost and kept apart from Kubernetes' deprecated pod phase Unknown, which no controller sets any more. It ends
// nothing, kills nothing and writes nothing; on the node only a proven stop ends the state, by the scope emptying or
// the owner's verified-scope kill (issue #1705). processes is the live count of the verified scope, the adopted worker's
// holder left out; ok is false when the Dispatch is not followed by this node, its shim still lives, its stop is
// proven, or nothing is left in its scope.
func (s *Supervisor) WorkerLost(id string) (lost bool, processes int, ok bool) {
	return s.workerLost(context.Background(), id)
}

// workerLost is WorkerLost with the caller's context for the scope's lookup.
func (s *Supervisor) workerLost(ctx context.Context, id string) (lost bool, processes int, ok bool) {
	w := s.get(id)
	if w == nil || !w.isConfirming() {
		return false, 0, false
	}

	if !workerShimDead(w) {
		return false, 0, false
	}

	if proven, _, _ := stopProof(w.dir, s.scopeOps().on()); proven {
		return false, 0, false
	}

	if !s.scopeOps().on() {
		// Without scopes the node cannot count what is left or kill it by the verified path; the stop stays as
		// unproven as it was, and there is nothing to show or alert (issue #1705's strict rule).
		return false, 0, false
	}

	dir, holder, err := s.verifiedScopeOf(ctx, id, w.dir, w.adopted)
	if err != nil {
		// A scope that is gone, as systemd removes it with its last process, is a proven stop, not a lost worker.
		return false, 0, false
	}

	pids, err := memlimit.ScopeProcs(dir)
	if err != nil {
		return false, 0, false
	}

	for _, pid := range pids {
		if pid != holder {
			processes++
		}
	}

	if processes == 0 {
		return false, 0, false
	}

	return true, processes, true
}

// workerShimDead says the worker's shim is gone: its pid is known and not alive, or the run directory holds a pid
// that is not.
func workerShimDead(w *Worker) bool {
	pid := w.shimPID()
	if pid == 0 {
		pid, _ = shim.PID(w.dir)
	}

	return pid == 0 || !shim.Alive(pid)
}
