package runner

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/bridge"
	"github.com/kl3inIT/hypomnema/internal/node/memlimit"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Scenario (issue #2576): a worker's shim never opens its socket because another worker filled the workers' slice,
// and the kernel killed processes of the starting worker's own scope for memory. The start's error says both, before
// the shim's stderr, rather than an empty "the shim did not open its input socket:". It waits socketWait.
func TestAStartThatTimesOutSaysTheSliceWasFull(t *testing.T) {
	t.Parallel()

	slice := t.TempDir()
	scope := filepath.Join(slice, memlimit.ScopeName("dsp_1"))
	require.NoError(t, os.MkdirAll(scope, 0o700))
	write := func(dir, name, content string) {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
	}
	write(slice, "memory.max", "15693860864\n")
	write(slice, "memory.current", "15600000000\n")
	write(slice, "memory.events", "low 0\nhigh 90\nmax 90\noom 25\noom_kill 25\n")
	limit := memlimit.Limit{SystemdRun: "systemd-run", Slice: slice}
	before := limit.Pressure("dsp_1")

	write(slice, "memory.current", "15693860864\n")
	write(slice, "memory.events", "low 0\nhigh 590\nmax 590\noom 26\noom_kill 26\n")
	write(scope, "memory.events", "low 0\nhigh 0\nmax 0\noom 1\noom_kill 1\n")

	run := t.TempDir()
	write(run, shim.StderrFile, "")
	err := waitSocket(t.Context(), run, func() string { return limit.Pressure("dsp_1").Since(before) })
	require.Error(t, err)
	assert.Equal(t, "the shim did not open its input socket: the kernel killed 1 process(es) of the worker's scope "+
		"for memory; the workers' slice hypomnema-workers.slice was full: memory.current 15693860864 of memory.max "+
		"15693860864 bytes, at its limit 500 times and 1 process(es) killed for memory while the shim started: ",
		err.Error())
}

// Scenario (issue #2576): the worker's scope refused forks at its pids limit and the worker finished anyway. The
// Dispatch fails pids_limited, the limit first in its summary and the worker's report after it, as after a kill for
// memory; a kill for memory, when both happened, is the reason.
func TestAWorkerAtItsPidsLimitEndsPidsLimited(t *testing.T) {
	t.Parallel()

	sup := newTestSupervisor(t, &Supervisor{})
	report := newReporter()
	dir := t.TempDir()
	require.NoError(t, bridge.Finish(bridge.Dir(dir), bridge.Final{Summary: "the tests pass"}))
	sup.ended(t.Context(), &Worker{id: "dsp_1", dir: dir, r: report, turn: &fakeTurn{done: true}, started: true},
		shim.Exit{Code: 0, PidsLimited: 3})

	require.Len(t, report.finished, 1)
	f := report.finished[0]
	assert.Equal(t, "worker_error", f.Class)
	code := 0
	assert.Equal(t, nodeproto.Exit{Kind: "exited", Code: &code, Reason: "pids_limited"}, f.Exit)
	assert.Equal(t, "pids_limited: this worker's scope refused 3 forks at its limit of tasks (TasksMax, the node's "+
		"default or its profile's limits.pids)\n\nthe tests pass", f.Summary)

	both := newReporter()
	sup.ended(t.Context(), &Worker{id: "dsp_1", dir: t.TempDir(), r: both, turn: &fakeTurn{}, started: true},
		shim.Exit{Code: -1, Signal: "killed", OOMKills: 1, PidsLimited: 3})
	require.Len(t, both.finished, 1)
	assert.Equal(t, "oom_killed", both.finished[0].Exit.Reason)
}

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
