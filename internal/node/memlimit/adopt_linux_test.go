package memlimit

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeCgroups is a host whose processes fork while they are moved: each listing of the worker's tree finds the
// process the last one forked, until every process is in a frozen cgroup, where none forks.
type fakeCgroups struct {
	in      map[int]string // the cgroup of each process
	frozen  map[string]bool
	forks   []int // the processes forked one after another, each by the one before it
	parent  map[int]int
	calls   []string
	started []int
	dirs    map[string]bool // the cgroup directories that are there
}

func (f *fakeCgroups) ops() cgroupOps {
	return cgroupOps{
		run: func(_ context.Context, argv ...string) ([]byte, error) {
			// StartTransientUnit moves the processes it lists into the scope.
			at := slices.Index(argv, "au")
			n, _ := strconv.Atoi(argv[at+1])
			for _, raw := range argv[at+2 : at+2+n] {
				pid, _ := strconv.Atoi(raw)
				f.started = append(f.started, pid)
				f.in[pid] = scopeDir
			}
			f.calls = append(f.calls, "start")

			return nil, nil
		},
		cgroupOf: func(pid int) (string, error) { return f.in[pid], nil },
		moveInto: func(dir string, pid int) error {
			f.in[pid] = dir
			f.calls = append(f.calls, "move "+strconv.Itoa(pid))

			return nil
		},
		freeze: func(dir string, frozen bool) error {
			f.frozen[dir] = frozen
			f.calls = append(f.calls, "freeze "+strconv.FormatBool(frozen))

			return nil
		},
		isDir: func(dir string) bool { return f.dirs[dir] },
		wait:  time.Second,
	}
}

// tree lists the worker's processes; right after it, a process outside a frozen cgroup forks the next one, which
// the listing missed.
func (f *fakeCgroups) tree() []int {
	var out []int
	for _, pid := range []int{100, 101, 102, 103, 104, 105} {
		if _, ok := f.in[pid]; ok {
			out = append(out, pid)
		}
	}

	if len(f.forks) > 0 {
		next := f.forks[0]
		if parent := f.parent[next]; !f.frozen[f.in[parent]] {
			f.forks = f.forks[1:]
			f.in[next] = f.in[parent]
		}
	}

	return out
}

const (
	daemonDir = "/sys/fs/cgroup/user.slice/user-1003.slice/user@1003.service/app.slice/hypomnema-node.service"
	scopeDir  = "/sys/fs/cgroup/user.slice/user-1003.slice/user@1003.service/hypomnema.slice/" +
		"hypomnema-workers.slice/hypomnema-worker-dsp_1.scope"
)

// Scenario (review round 2's repro): while an adopted worker is moved, a process forked after the first listing
// forks again after the second, before it is moved itself. Every process ends in the scope, the scope is frozen
// while the stragglers are moved and thawed after, and none is left in the daemon's cgroup (issue #1313 row 1).
func TestAdoptMovesWhatTheWorkerForksDuringTheMove(t *testing.T) {
	t.Parallel()

	f := &fakeCgroups{
		in:     map[int]string{100: daemonDir, 101: daemonDir, 102: daemonDir},
		frozen: map[string]bool{},
		forks:  []int{103, 104, 105},
		parent: map[int]int{103: 102, 104: 103, 105: 104},
	}

	l := Limit{SystemdRun: "systemd-run", Systemctl: "systemctl", Busctl: "busctl"}
	dir, err := l.adopt(t.Context(), f.ops(), "dsp_1", Limits{}, f.tree, 0)
	require.NoError(t, err)
	assert.Equal(t, scopeDir, dir)

	require.Len(t, f.in, 6, "every fork happened")
	for pid, in := range f.in {
		assert.Equal(t, scopeDir, in, "process %d is in the worker's scope", pid)
	}
	assert.Equal(t, []int{100, 101, 102}, f.started, "the scope was made with the first listing")

	assert.Equal(t, "start", f.calls[0])
	assert.Equal(t, "freeze true", f.calls[1], "the scope is frozen before the stragglers are moved")
	assert.Equal(t, "freeze false", f.calls[len(f.calls)-1], "and thawed after")
	assert.False(t, f.frozen[scopeDir])
}

// Scenario (review round 3's repro): an outside parent forks a child and exits between the listing and the read of
// its cgroup. Its read fails; that is no "nothing outside": adoption lists again, finds the child the shim reaped
// under it, and moves it before it reports done (issue #1313 row 1).
func TestAdoptCountsAProcessItCouldNotReadAsUnsettled(t *testing.T) {
	t.Parallel()

	f := &fakeCgroups{in: map[int]string{100: daemonDir, 101: daemonDir}, frozen: map[string]bool{}}
	ops := f.ops()
	ops.wait = time.Second

	listed := 0
	tree := func() []int {
		listed++
		switch listed {
		case 1:
			return []int{100, 101}
		case 2:
			// 102 forked 106 after the scope was made, then exited before its cgroup was read.
			f.in[106] = daemonDir

			return []int{100, 101, 102}
		default:
			return []int{100, 101, 106}
		}
	}

	read := ops.cgroupOf
	ops.cgroupOf = func(pid int) (string, error) {
		if pid == 102 {
			return "", os.ErrNotExist
		}

		return read(pid)
	}

	l := Limit{SystemdRun: "systemd-run", Systemctl: "systemctl", Busctl: "busctl"}
	dir, err := l.adopt(t.Context(), ops, "dsp_1", Limits{}, tree, 0)
	require.NoError(t, err)
	assert.Equal(t, scopeDir, dir)
	assert.Equal(t, scopeDir, f.in[106], "the child of the process that could not be read is moved")
	assert.GreaterOrEqual(t, listed, 4, "done only after a listing that read every process inside")
}

// Scenario (review round 3's repro): every listing finds a process outside that cannot be moved. Past its bound,
// adoption fails, with the scope thawed, rather than reporting done.
func TestAdoptFailsPastItsBound(t *testing.T) {
	t.Parallel()

	f := &fakeCgroups{in: map[int]string{100: daemonDir, 101: daemonDir}, frozen: map[string]bool{}}
	ops := f.ops()
	ops.wait = 100 * time.Millisecond
	ops.moveInto = func(string, int) error { return nil } // the move never takes

	// 107 is forked after the scope was made, and never moves.
	listed := 0
	tree := func() []int {
		listed++
		if listed == 1 {
			return []int{100, 101}
		}

		f.in[107] = daemonDir

		return []int{100, 101, 107}
	}

	l := Limit{SystemdRun: "systemd-run", Systemctl: "systemctl", Busctl: "busctl"}
	_, err := l.adopt(t.Context(), ops, "dsp_1", Limits{}, tree, 0)
	require.ErrorContains(t, err, "still outside")
	assert.False(t, f.frozen[scopeDir], "the scope is thawed")
}

// Scenario (review round 3's repro): the thaw cannot be written. Adoption fails with it, rather than leaving a frozen
// worker behind a success.
func TestAdoptReturnsAThawError(t *testing.T) {
	t.Parallel()

	f := &fakeCgroups{in: map[int]string{100: daemonDir}, frozen: map[string]bool{}}
	ops := f.ops()
	ops.wait = time.Second
	freeze := ops.freeze
	ops.freeze = func(dir string, frozen bool) error {
		if !frozen {
			return errors.New("permission denied")
		}

		return freeze(dir, frozen)
	}

	l := Limit{SystemdRun: "systemd-run", Systemctl: "systemctl", Busctl: "busctl"}
	_, err := l.adopt(t.Context(), ops, "dsp_1", Limits{}, func() []int { return []int{100} }, 0)
	require.ErrorContains(t, err, "thawing")
}

// Scenario (review round 3's repro): a daemon froze a worker's scope and died before it thawed it. The next daemon
// finds the shim already in the slice: it thaws the scope before it returns.
func TestAdoptThawsAScopeItFindsFrozen(t *testing.T) {
	t.Parallel()

	f := &fakeCgroups{in: map[int]string{100: scopeDir, 101: scopeDir}, frozen: map[string]bool{scopeDir: true}}
	ops := f.ops()
	ops.wait = time.Second

	l := Limit{SystemdRun: "systemd-run", Systemctl: "systemctl", Busctl: "busctl"}
	dir, err := l.adopt(t.Context(), ops, "dsp_1", Limits{}, func() []int { return []int{100, 101} }, 0)
	require.NoError(t, err)
	assert.Equal(t, scopeDir, dir)
	assert.False(t, f.frozen[scopeDir], "the scope found frozen is thawed")
	assert.NotContains(t, f.calls, "start", "no new scope is made")
}

func TestAdoptResumesAnInterruptedMoveBeforeThawing(t *testing.T) {
	t.Parallel()

	f := &fakeCgroups{
		in:     map[int]string{100: scopeDir, 101: daemonDir},
		frozen: map[string]bool{scopeDir: true},
		forks:  []int{102},
		parent: map[int]int{102: 101},
	}
	ops := f.ops()
	freeze := ops.freeze
	ops.freeze = func(dir string, frozen bool) error {
		if !frozen {
			assert.Equal(t, scopeDir, f.in[101], "the child is inside before thaw")
			assert.Equal(t, scopeDir, f.in[102], "the new grandchild is inside before thaw")
		}

		return freeze(dir, frozen)
	}

	l := Limit{SystemdRun: "systemd-run", Systemctl: "systemctl", Busctl: "busctl"}
	dir, err := l.adopt(t.Context(), ops, "dsp_1", Limits{}, f.tree, 0)
	require.NoError(t, err)
	assert.Equal(t, scopeDir, dir)
	assert.False(t, f.frozen[scopeDir])
	assert.NotContains(t, f.calls, "start", "the existing scope is reused")
}

// Scenario (PR #1404 review round 1): the shim is in another Dispatch's scope in the slice, as a worker running the
// tests in its own scope is. Adoption makes this Dispatch's scope and never freezes or fills the other one.
func TestAdoptLeavesAnotherDispatchsScopeAlone(t *testing.T) {
	t.Parallel()

	other := strings.Replace(scopeDir, "dsp_1", "dsp_OTHER", 1)
	f := &fakeCgroups{in: map[int]string{100: other, 101: daemonDir}, frozen: map[string]bool{}}

	l := Limit{SystemdRun: "systemd-run", Systemctl: "systemctl", Busctl: "busctl"}
	dir, err := l.adopt(t.Context(), f.ops(), "dsp_1", Limits{}, f.tree, 0)
	require.NoError(t, err)
	assert.Equal(t, scopeDir, dir)
	assert.Equal(t, "start", f.calls[0], "this Dispatch's scope is made")
	assert.NotContains(t, f.frozen, other, "the other scope is never frozen")
	for pid, in := range f.in {
		assert.Equal(t, scopeDir, in, "process %d", pid)
	}
}

// Scenario (issue #2576): an adopted worker's scope gets the same limits as a started one's: the defaults, or its
// profile's own.
func TestAnAdoptedWorkersScopeGetsTheScopesLimits(t *testing.T) {
	t.Parallel()

	slice := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(slice, "memory.max"), []byte("15693860864\n"), 0o600))
	l := Limit{SystemdRun: "systemd-run", Systemctl: "systemctl", Busctl: "busctl", Slice: slice}

	argv := strings.Join(l.startScope("dsp_1", Limits{}, []int{100}), " ")
	assert.Contains(t, argv, " MemoryMax t 7846930432 TasksMax t 4096 0")
	assert.Contains(t, argv, " StartTransientUnit ssa(sv)a(sa(sv)) hypomnema-worker-dsp_1.scope fail 5 ")

	argv = strings.Join(l.startScope("dsp_1", Limits{Memory: 64 << 20, Pids: 8192}, []int{100}), " ")
	assert.Contains(t, argv, " MemoryMax t 67108864 TasksMax t 8192 0")
}

// Scenario (issue #2576 item 3, risk 1 of its design): a daemon restarts while a worker whose shim split its scope
// runs. The shim is in the scope's supervisor/ and the worker's tree in its worker/. The scope is reused, not made
// again; the holder the daemon started goes to supervisor/ and a process found outside to worker/, never to the scope's
// own cgroup, which the kernel refuses once its controllers are on for its children.
func TestAdoptKeepsASplitScopeSplit(t *testing.T) {
	t.Parallel()

	supervisor, worker := scopeDir+"/"+SupervisorCgroup, scopeDir+"/"+WorkerCgroup
	const holder = 103
	f := &fakeCgroups{
		in:     map[int]string{100: supervisor, 101: worker, 102: daemonDir, holder: daemonDir},
		frozen: map[string]bool{},
		dirs:   map[string]bool{supervisor: true, worker: true},
	}

	l := Limit{SystemdRun: "systemd-run", Systemctl: "systemctl", Busctl: "busctl", Split: true}
	dir, err := l.adopt(t.Context(), f.ops(), "dsp_1", Limits{}, f.tree, holder)
	require.NoError(t, err)
	assert.Equal(t, scopeDir, dir, "the split scope is the Dispatch's scope")
	assert.NotContains(t, f.calls, "start", "the existing scope is reused")
	assert.Equal(t, supervisor, f.in[100], "the shim stays in supervisor/")
	assert.Equal(t, worker, f.in[101], "the worker stays in worker/")
	assert.Equal(t, worker, f.in[102], "a process outside goes to worker/")
	assert.Equal(t, supervisor, f.in[holder], "the holder goes to supervisor/")
	assert.False(t, f.frozen[scopeDir], "the scope is thawed")
}
