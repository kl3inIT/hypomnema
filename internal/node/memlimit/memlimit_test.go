package memlimit

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Scenario: the control plane sends a node's allocatable memory; the workers' slice gets it as MemoryMax, and as
// MemoryHigh too, so a worker over it is killed rather than throttled without end, with no swap. A ceiling of 0 has
// no properties: it never lifts the one applied (issue #1313 rows 2, 3; the owner, 2026-11-28, after the live check;
// review round 1).
func TestSlicePropertiesAreTheCeilingAsMaxAndHighAndNoSwap(t *testing.T) {
	t.Parallel()

	// A 32 GB node's 33652387840 bytes, less a reserve of 4 GiB and the 1 GiB floor.
	assert.Equal(t, []string{"MemoryMax=28283678720", "MemoryHigh=28283678720", "MemorySwapMax=0"},
		SliceProperties(33652387840-5<<30))
	assert.Equal(t, []string{"MemoryMax=536870912", "MemoryHigh=536870912", "MemorySwapMax=0"},
		SliceProperties(512<<20))
	assert.Equal(t, []string{"MemoryMax=100", "MemoryHigh=100", "MemorySwapMax=0"}, SliceProperties(100))
	assert.Nil(t, SliceProperties(0), "a ceiling of 0 is none to apply, never infinity")
	assert.Nil(t, SliceProperties(-1))
}

// Scenario: the shim reads its scope's memory.events when its worker exits; the oom_kill line says how many of its
// processes the kernel killed for memory (issue #1313 row 4).
func TestOOMKillsReadsMemoryEvents(t *testing.T) {
	t.Parallel()

	n, err := OOMKills([]byte("low 0\nhigh 4813\nmax 35\noom 1\noom_kill 1\noom_group_kill 0\n"))
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)

	n, err = OOMKills([]byte("low 0\nhigh 0\nmax 0\noom 0\noom_kill 0\n"))
	require.NoError(t, err)
	assert.Equal(t, int64(0), n)

	_, err = OOMKills([]byte("low 0\nhigh 0\n"))
	require.Error(t, err, "a file without oom_kill is no count")

	_, err = OOMKills([]byte("oom_kill x\n"))
	require.Error(t, err)
}

// Scenario: a worker runs in a scope of its own inside the workers' slice, which keeps going after the kernel kills
// one of its processes (issue #1313 rows 1, 4, 5). Every scope gets a TasksMax, and a MemoryMax of half the slice
// when its profile sets no limits.memory; a profile's own limits.memory and limits.pids win (issue #2576). A slice
// without a ceiling gives no default MemoryMax. With the limit off the worker runs as it did.
func TestScopeRunsTheWorkerInTheSliceWithItsLimits(t *testing.T) {
	t.Parallel()

	slice := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(slice, "memory.max"), []byte("15693860864\n"), 0o600))
	on := Limit{SystemdRun: "/usr/bin/systemd-run", Systemctl: "/usr/bin/systemctl", OOMPolicy: true, Slice: slice}
	head := []string{
		"/usr/bin/systemd-run", "--user", "--scope", "--quiet", "--collect", "--slice=hypomnema-workers.slice",
		"--unit=hypomnema-worker-dsp_1.scope", "--property=OOMPolicy=continue",
	}

	assert.Equal(t, append(slices.Clone(head), "--property=MemoryMax=7846930432", "--property=TasksMax=4096", "--"),
		on.Scope("dsp_1", Limits{}), "the defaults: half the slice, 4096 tasks")
	assert.Equal(t, append(slices.Clone(head), "--property=MemoryMax=4294967296", "--property=TasksMax=16384", "--"),
		on.Scope("dsp_1", Limits{Memory: 4 << 30, Pids: 16384}), "the profile's own")

	noCeiling := on
	noCeiling.Slice = t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(noCeiling.Slice, "memory.max"), []byte("max\n"), 0o600))
	assert.Equal(t, append(slices.Clone(head), "--property=TasksMax=4096", "--"), noCeiling.Scope("dsp_1", Limits{}))

	older := on
	older.OOMPolicy = false
	assert.NotContains(t, older.Scope("dsp_1", Limits{}), "--property=OOMPolicy=continue")

	assert.Nil(t, Limit{Reason: "no systemd"}.Scope("dsp_1", Limits{Memory: 4 << 30}))
}

// Scenario (issue #2576 item 3): where the probe split a scope, a worker's scope is delegated the memory and pids
// controllers and gets no limit of its own: the limits are its worker's cgroup's, which the shim writes, so the shim
// does not count in them.
func TestASplitScopeIsDelegatedAndLeavesTheLimitsToTheWorker(t *testing.T) {
	t.Parallel()

	slice := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(slice, "memory.max"), []byte("15693860864\n"), 0o600))
	split := Limit{SystemdRun: "/usr/bin/systemd-run", Systemctl: "/usr/bin/systemctl", OOMPolicy: true, Slice: slice,
		Split: true}

	assert.Equal(t, []string{
		"/usr/bin/systemd-run", "--user", "--scope", "--quiet", "--collect", "--slice=hypomnema-workers.slice",
		"--unit=hypomnema-worker-dsp_1.scope", "--property=OOMPolicy=continue", "--property=Delegate=memory pids", "--",
	}, split.Scope("dsp_1", Limits{Memory: 4 << 30, Pids: 16384}))
	assert.Equal(t, Limits{Memory: 7846930432, Pids: DefaultTasksMax}, split.ScopeLimits(Limits{}),
		"the worker's cgroup takes the same defaults")
}

// Scenario (issue #2576 item 3): the scope of a cgroup is the cgroup itself, or the worker's scope it is under, as a
// split scope's supervisor/ and worker/ are; anything else is in no worker's scope.
func TestScopeAboveIsTheWorkersScope(t *testing.T) {
	t.Parallel()

	slice := "/sys/fs/cgroup/user.slice/user-1000.slice/user@1000.service/hypomnema.slice/" + nodeproto.WorkerSlice
	scope := slice + "/hypomnema-worker-dsp_1.scope"
	assert.Equal(t, scope, ScopeAbove(scope))
	assert.Equal(t, scope, ScopeAbove(scope+"/supervisor"))
	assert.Equal(t, scope, ScopeAbove(scope+"/worker"))
	assert.Equal(t, scope, ScopeAbove(scope+"/worker/made-by-the-agent"))
	assert.Empty(t, ScopeAbove(slice))
	assert.Empty(t, ScopeAbove(slice+"/probe-1.scope"), "not a worker's scope")
	assert.Empty(t, ScopeAbove("/sys/fs/cgroup/user.slice/hypomnema-worker-dsp_1.scope"), "outside the slice")
	assert.Empty(t, ScopeAbove(""))
}

// Scenario (issue #2576 item 3): a start that timed out in a split scope says its worker's limit, not the scope's
// "max".
func TestPressureReadsASplitScopesWorkerLimit(t *testing.T) {
	t.Parallel()

	slice := t.TempDir()
	scope := filepath.Join(slice, ScopeName("dsp_1"))
	worker := filepath.Join(scope, WorkerCgroup)
	require.NoError(t, os.MkdirAll(worker, 0o700))
	for path, content := range map[string]string{
		filepath.Join(scope, "memory.events"):   "low 0\nhigh 0\nmax 3\noom 1\noom_kill 1\n",
		filepath.Join(scope, "memory.current"):  "2200000000\n",
		filepath.Join(scope, "memory.max"):      "max\n",
		filepath.Join(worker, "memory.current"): "2147483648\n",
		filepath.Join(worker, "memory.max"):     "2147483648\n",
	} {
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}

	assert.Equal(t, "the kernel killed 1 process(es) of the worker's scope for memory: memory.current 2147483648 of "+
		"memory.max 2147483648 bytes", Limit{SystemdRun: "systemd-run", Slice: slice}.Pressure("dsp_1").Since(Pressure{}))
}

// Scenario (issue #2576): the default MemoryMax is half the slice, at least 4 GiB (OpenHands' --memory 4g), never
// over the slice; a slice without a ceiling gives none.
func TestDefaultScopeMemoryIsAShareOfTheSlice(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ slice, want int64 }{
		{slice: 15693860864, want: 7846930432},  // 15.6 GB slice
		{slice: 32623456256, want: 16311728128}, // 32.6 GB slice
		{slice: 6 << 30, want: 4 << 30},
		{slice: 2 << 30, want: 2 << 30},
		{slice: 0, want: 0},
	} {
		assert.Equal(t, tc.want, nodeproto.DefaultScopeMemory(tc.slice), "slice %d", tc.slice)
	}
}

// Scenario (issue #2576): a start timed out while another worker filled the slice, or while the kernel killed the
// starting worker's own processes for memory; the start's error says so. A start that timed out for another cause
// says nothing of memory, and a scope already gone says nothing of itself.
func TestPressureSaysWhyAStartTimedOut(t *testing.T) {
	t.Parallel()

	slice := t.TempDir()
	scope := filepath.Join(slice, ScopeName("dsp_1"))
	require.NoError(t, os.MkdirAll(scope, 0o700))
	write := func(dir, name, content string) {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
	}
	l := Limit{SystemdRun: "systemd-run", Slice: slice}

	write(slice, "memory.max", "15693860864\n")
	write(slice, "memory.current", "9000000000\n")
	write(slice, "memory.events.local", "low 0\nhigh 10\nmax 10\noom 2\noom_kill 0\n")
	write(scope, "memory.events", "low 0\nhigh 0\nmax 0\noom 0\noom_kill 0\n")
	before := l.Pressure("dsp_1")
	assert.Empty(t, l.Pressure("dsp_1").Since(before), "nothing happened")

	write(slice, "memory.current", "15693860864\n")
	write(slice, "memory.events.local", "low 0\nhigh 4010\nmax 4010\noom 27\noom_kill 0\n")
	assert.Equal(t, "the workers' slice hypomnema-workers.slice was full: memory.current 15693860864 of memory.max "+
		"15693860864 bytes, at its own limit 4000 times and out of memory 25 times while the shim started",
		l.Pressure("dsp_1").Since(before))

	write(scope, "memory.current", "2147483648\n")
	write(scope, "memory.max", "4294967296\n")
	write(scope, "memory.events", "low 0\nhigh 0\nmax 3\noom 1\noom_kill 1\n")
	assert.True(t, strings.HasPrefix(l.Pressure("dsp_1").Since(before),
		"the kernel killed 1 process(es) of the worker's scope for memory: memory.current 2147483648 of memory.max "+
			"4294967296 bytes; the workers' slice"))

	require.NoError(t, os.RemoveAll(scope))
	write(slice, "memory.current", "9000000000\n")
	write(slice, "memory.events.local", "low 0\nhigh 10\nmax 10\noom 2\noom_kill 0\n")
	assert.Empty(t, l.Pressure("dsp_1").Since(before), "the scope is gone and the slice was not full")

	assert.Empty(t, Limit{}.Pressure("dsp_1").Since(before), "no slice")
}

// Scenario (issue #2576): a scope's pids.events counts the forks refused at its pids.max.
func TestPidsHitsReadsPidsEvents(t *testing.T) {
	t.Parallel()

	n, err := PidsHits([]byte("max 71\n"))
	require.NoError(t, err)
	assert.Equal(t, int64(71), n)

	_, err = PidsHits([]byte(""))
	require.Error(t, err)
}

// Scenario: the node says at hello whether its workers' memory is limited, and why not (issue #1313 row 6).
func TestHelloSaysWhyMemoryIsNotLimited(t *testing.T) {
	t.Parallel()

	assert.Equal(t, &nodeproto.MemoryLimit{On: true}, Limit{SystemdRun: "/usr/bin/systemd-run"}.Hello())
	assert.Equal(t, &nodeproto.MemoryLimit{Reason: "no systemd"}, Limit{Reason: "no systemd"}.Hello())
}

// Scenario: the ceiling comes at hello and with every heartbeat's acknowledgement; the slice is set when it changes,
// not at each heartbeat, and one that failed is set again at the next. A node without the limit runs nothing.
func TestCeilingIsAppliedWhenItChanges(t *testing.T) {
	t.Parallel()

	var calls [][]string

	fail := false
	c := &Ceiling{
		Limit: Limit{SystemdRun: "systemd-run", Systemctl: "systemctl"},
		Run: func(_ context.Context, argv ...string) ([]byte, error) {
			calls = append(calls, argv)
			if fail {
				return []byte("Failed to connect to bus"), errors.New("exit status 1")
			}

			return nil, nil
		},
	}

	c.Apply(t.Context(), 8<<30)
	c.Apply(t.Context(), 8<<30)
	require.Len(t, calls, 1)
	assert.Equal(t, []string{
		"systemctl", "--user", "set-property", "hypomnema-workers.slice",
		"MemoryMax=8589934592", "MemoryHigh=8589934592", "MemorySwapMax=0",
	}, calls[0])

	fail = true
	c.Apply(t.Context(), 6<<30)
	require.Len(t, calls, 2)

	fail = false
	c.Apply(t.Context(), 6<<30)
	require.Len(t, calls, 3, "a ceiling that failed is tried again")

	// An Allocatable of 0 (the owner reserved all the node's memory) never lifts the ceiling: the last one stays
	// (issue #1313, review round 1).
	c.Apply(t.Context(), 0)
	c.Apply(t.Context(), -1)
	require.Len(t, calls, 3, "no ceiling of 0 or infinity is applied")

	fresh := &Ceiling{Limit: c.Limit, Run: c.Run}
	fresh.Apply(t.Context(), 0)
	require.Len(t, calls, 3, "a node that never had a ceiling is not given infinity either")

	off := &Ceiling{Limit: Limit{Reason: "no systemd"}, Run: func(context.Context, ...string) ([]byte, error) {
		t.Fatal("a node without the limit sets nothing")

		return nil, nil
	}}
	off.Apply(t.Context(), 8<<30)
}

// Scenario (issue #2576, review round 1): another worker reached its own scope's memory.max while this one started.
// The kernel adds that scope's events to the slice's hierarchical memory.events, but the slice itself was not full:
// its memory.events.local did not move, so the start's error does not say the slice was full.
func TestPressureDoesNotBlameTheSliceForAnotherScopesLimit(t *testing.T) {
	t.Parallel()

	slice := t.TempDir()
	scope := filepath.Join(slice, ScopeName("dsp_1"))
	require.NoError(t, os.MkdirAll(scope, 0o700))
	write := func(dir, name, content string) {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
	}
	l := Limit{SystemdRun: "systemd-run", Slice: slice}

	write(slice, "memory.max", "32623456256\n")
	write(slice, "memory.current", "4294967296\n")
	write(slice, "memory.events", "low 0\nhigh 0\nmax 0\noom 0\noom_kill 0\n")
	write(slice, "memory.events.local", "low 0\nhigh 0\nmax 0\noom 0\noom_kill 0\n")
	write(scope, "memory.events", "low 0\nhigh 0\nmax 0\noom 0\noom_kill 0\n")
	before := l.Pressure("dsp_1")

	write(slice, "memory.events", "low 0\nhigh 0\nmax 40\noom 1\noom_kill 1\n")
	assert.Empty(t, l.Pressure("dsp_1").Since(before), "another scope's limit is not the slice's")
}
