package runner

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/memlimit"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
)

// Scenario (issue #2576, the item-3 design's measurement 7): a fork storm reached the pids limit of the flat scope
// the shim shares with its worker, and the Go shim died making a thread, so it counted nothing. The daemon reads the
// scope's pids.events: the shim's death names the pids limit, and the end the stop confirms is pids_limited, not an
// unexplained death.
func TestAShimThatDiedAtThePidsLimitIsSaidPidsLimited(t *testing.T) {
	t.Parallel()

	scope := filepath.Join(t.TempDir(), memlimit.ScopeName("dsp_1"))
	require.NoError(t, os.MkdirAll(scope, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(scope, "memory.events"), []byte("oom_kill 0\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(scope, "pids.events"), []byte("max 212\n"), 0o600))

	sup := newTestSupervisor(t, &Supervisor{})
	report := newReporter()
	w := &Worker{id: "dsp_1", dir: t.TempDir(), r: report, turn: &fakeTurn{}, started: true, scope: scope,
		scopeTried: true}

	assert.Equal(t, "the shim died: pids_limited: this worker's scope refused 212 forks at its limit of tasks "+
		"(TasksMax, the node's default or its profile's limits.pids)", sup.whyGone(w, "the shim died"))

	sup.ended(t.Context(), w, shim.Exit{Code: -1, Error: "the shim died"})
	require.Len(t, report.finished, 1)
	assert.Equal(t, "pids_limited", report.finished[0].Exit.Reason)
}

// Scenario (issue #2576, review round 1): the shim died at the pids limit before the daemon first read its scope, so
// no scope path was kept; the scope, still holding the worker's other processes, is found by its unit's name, and the
// death names the pids limit.
func TestAShimThatDiedBeforeItsScopeWasReadIsSaidPidsLimited(t *testing.T) {
	t.Parallel()

	slice := filepath.Join(t.TempDir(), "hypomnema-workers.slice")
	scope := filepath.Join(slice, memlimit.ScopeName("dsp_1"))
	require.NoError(t, os.MkdirAll(scope, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(scope, "memory.events"), []byte("oom_kill 0\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(scope, "pids.events"), []byte("max 4\n"), 0o600))

	sup := newTestSupervisor(t, &Supervisor{Memory: memlimit.Limit{SystemdRun: "systemd-run", Slice: slice}})
	w := &Worker{id: "dsp_1", dir: t.TempDir(), r: newReporter(), turn: &fakeTurn{}, started: true}

	assert.Equal(t, "the shim died: pids_limited: this worker's scope refused 4 forks at its limit of tasks "+
		"(TasksMax, the node's default or its profile's limits.pids)", sup.whyGone(w, "the shim died"))
}
