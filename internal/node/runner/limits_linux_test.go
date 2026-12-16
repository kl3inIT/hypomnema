package runner

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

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

// Scenario (issue #2576 item 3, acceptance check 7 of its design): the daemon restarts while a worker whose shim split
// its scope runs. The new daemon adopts it into the same scope rather than stopping it: the holder it starts goes to
// the scope's supervisor/ beside the shim, the worker stays in worker/, and a later stop the owner asks is confirmed.
// It runs only when HYPOMNEMA_TEST_SYSTEMD_SCOPE is set: the user's real systemd makes the scope.
func TestARestartedDaemonAdoptsASplitWorker(t *testing.T) {
	if os.Getenv("HYPOMNEMA_TEST_SYSTEMD_SCOPE") == "" {
		t.Skip("set HYPOMNEMA_TEST_SYSTEMD_SCOPE=1 to start a real systemd scope")
	}

	limit := memlimit.Probe(t.Context())
	require.True(t, limit.On(), limit.Reason)
	require.True(t, limit.Split, limit.SplitReason)

	// An adopted worker's holder keeps its scope past the worker's end, until a cleanup proves the stop (issue #1705,
	// I4): one left by an earlier test of this Dispatch's name would refuse this test's scope, and this test's would
	// refuse the next.
	killLeftover := func() {
		if scope, err := limit.ScopeDir(context.Background(), "dsp_1"); err == nil {
			_ = memlimit.KillScope(scope)
		}
	}
	killLeftover()
	t.Cleanup(killLeftover)

	g := newRig(t, "hang")
	g.sup.Memory = limit
	g.start(newReporter())

	pid, err := shim.PID(g.sup.dir("dsp_1"))
	require.NoError(t, err)
	scope, err := limit.ScopeDir(t.Context(), "dsp_1")
	require.NoError(t, err)
	cgroupOf := func(pid int) string {
		raw, _ := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cgroup"))
		return "/sys/fs/cgroup" + strings.TrimPrefix(strings.TrimSpace(string(raw)), "0::")
	}
	tree := shim.Tree(pid)
	require.GreaterOrEqual(t, len(tree), 2, "the shim and the fake CLI under it")
	assert.Equal(t, scope+"/supervisor", cgroupOf(pid))
	assert.Equal(t, scope+"/worker", cgroupOf(tree[1]))

	again := g.restart()
	again.sup.Memory = limit
	second := newReporter()
	require.NoError(t, again.sup.Adopt(t.Context(), again.rt, again.dispatch(), second))

	var holder int
	require.Eventually(t, func() bool {
		var held string
		held, holder = memlimit.Held(again.sup.dir("dsp_1"))
		return held == scope
	}, 10*time.Second, 20*time.Millisecond, "the holder keeps the split scope")
	assert.Equal(t, scope+"/supervisor", cgroupOf(holder))
	assert.Equal(t, scope+"/supervisor", cgroupOf(pid), "the shim stays")
	assert.Equal(t, scope+"/worker", cgroupOf(tree[1]), "the worker stays")
	assert.Never(t, func() bool { return second.ends() > 0 }, time.Second, 50*time.Millisecond,
		"the adopted worker runs on")

	again.sup.Stop("dsp_1")
	second.wait(t)
	assert.Equal(t, 1, second.stopped)
}
