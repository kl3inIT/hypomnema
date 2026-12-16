package shim

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/memlimit"
)

func init() {
	platformWorkers["storm"] = stormWorker
	platformWorkers["hog-parent"] = hogParent
	platformWorkers["hog"] = hog
}

// stormWorker forks lasting processes until a fork fails, as the fork storm of issue #2576 did, says so in storm-hit,
// and exits a while after, leaving them to its shim.
func stormWorker() int {
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		return 1
	}
	var kids []*exec.Cmd
	for range 10000 {
		kid := exec.Command(sleep, "60") //nolint:noctx,gosec // sleep from PATH; the storm outlives every context
		if err := kid.Start(); err != nil {
			_ = os.WriteFile("storm-hit", []byte(err.Error()), 0o600)
			break
		}
		kids = append(kids, kid)
	}
	if len(kids) == 0 {
		return 1
	}
	if err := os.WriteFile("child.pid", []byte(strconv.Itoa(kids[0].Process.Pid)), 0o600); err != nil {
		return 1
	}
	time.Sleep(3 * time.Second)
	return 0
}

// hogParent starts a child that allocates past the worker's memory limit, writes hog-killed once the kernel killed it,
// and exits a while after.
func hogParent() int {
	exe, err := os.Executable()
	if err != nil {
		return 1
	}
	err = exec.Command(exe, "shim-test-worker", "hog").Run() //nolint:noctx,gosec // the test's own binary
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		_ = os.WriteFile("hog-killed", []byte(exit.String()), 0o600)
	}
	time.Sleep(time.Second)
	return 0
}

func hog() int {
	b := make([]byte, 512<<20)
	for i := range b {
		b[i] = 1
	}
	return 0
}

// Scenario (issue #2576 item 3): the shim's worker starts with an OOM score 500 above its shim's, capped at the
// kernel's maximum.
func TestTheWorkersOOMScoreIsAboveItsShims(t *testing.T) {
	t.Parallel()

	for own, want := range map[int]int{0: 500, 100: 600, 200: 700, 600: 1000, 1000: 1000, -1000: -500} {
		assert.Equal(t, want, workerOOMScore(own), "a shim at %d", own)
	}
}

// startSplitShim starts a shim running mode in its Dispatch's own scope, split, with limits on its worker, and returns
// its run directory and scope. It runs only when HYPOMNEMA_TEST_SYSTEMD_SCOPE is set: the shim runs in a transient
// unit of the user's systemd, the test's own.
func startSplitShim(t *testing.T, mode string, limits memlimit.Limits) (string, string) {
	t.Helper()
	if os.Getenv("HYPOMNEMA_TEST_SYSTEMD_SCOPE") == "" {
		t.Skip("set HYPOMNEMA_TEST_SYSTEMD_SCOPE=1 to start a real systemd scope")
	}
	limit := memlimit.Probe(t.Context())
	require.True(t, limit.On(), limit.Reason)
	require.True(t, limit.Split, limit.SplitReason)

	dir := shimTestDir(t)
	exe, err := os.Executable()
	require.NoError(t, err)
	spec := Spec{Argv: []string{exe, "shim-test-worker", mode}, Dir: dir, Env: os.Environ(), MemoryScope: true,
		Worker: &limits}
	require.NoError(t, WriteSpec(dir, spec))
	_, err = Start(exe, dir, limit.Scope(filepath.Base(dir), memlimit.Limits{})...)
	require.NoError(t, err)
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if scope, err := limit.ScopeDir(cleanCtx, filepath.Base(dir)); err == nil {
			_ = memlimit.KillScope(scope)
		}
	})

	var scope string
	require.Eventually(t, func() bool {
		scope, err = limit.ScopeDir(t.Context(), filepath.Base(dir))
		return err == nil
	}, 10*time.Second, 20*time.Millisecond)
	return dir, scope
}

func waitFile(t *testing.T, dir, name string) string {
	t.Helper()
	var raw []byte
	require.Eventually(t, func() bool {
		var err error
		raw, err = os.ReadFile(filepath.Join(dir, name)) //nolint:gosec // the test's own directory
		return err == nil
	}, 20*time.Second, 20*time.Millisecond, "no %s", name)
	return string(raw)
}

func cgroupFile(t *testing.T, dir, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, name)) //nolint:gosec // the kernel's file
	require.NoError(t, err)
	return strings.TrimSpace(string(raw))
}

func procFile(t *testing.T, pid int, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), name)) //nolint:gosec // the kernel's file
	require.NoError(t, err)
	return strings.TrimSpace(string(raw))
}

func recordedWorker(t *testing.T, dir string) int {
	t.Helper()
	var w workerIdentity
	require.NoError(t, json.Unmarshal([]byte(waitFile(t, dir, workerIdentityFile)), &w))
	return w.PID
}

// Scenario (issue #2576 item 3, acceptance checks 1 to 3 of its design): a worker forks until its cgroup's pids.max
// refuses a fork. The shim sits in its scope's supervisor/ and the worker and its children in worker/, which alone
// carries the limits; the scope's own cgroup holds no process. The worker and its child have an OOM score 500 above
// the shim's, which keeps the test's own. The storm does not reach the shim: once the worker exits, the shim drains
// what it left and records its exit with the refused forks, and the whole scope is then empty.
func TestARealSplitScopeKeepsItsShimThroughAForkStorm(t *testing.T) {
	limits := memlimit.Limits{Memory: 256 << 20, Pids: 48}
	dir, scope := startSplitShim(t, "storm", limits)

	hit := waitFile(t, dir, "storm-hit")
	assert.Contains(t, hit, syscall.EAGAIN.Error(), "the fork failed at the pids limit")
	child, err := strconv.Atoi(waitFile(t, dir, "child.pid"))
	require.NoError(t, err)
	shimPID, err := PID(dir)
	require.NoError(t, err)
	worker := recordedWorker(t, dir)

	assert.Equal(t, "0::"+strings.TrimPrefix(scope, "/sys/fs/cgroup")+"/supervisor", procFile(t, shimPID, "cgroup"))
	for _, pid := range []int{worker, child} {
		assert.Equal(t, "0::"+strings.TrimPrefix(scope, "/sys/fs/cgroup")+"/worker", procFile(t, pid, "cgroup"),
			"process %d", pid)
	}
	assert.Empty(t, cgroupFile(t, scope, "cgroup.procs"), "no process in the scope's own cgroup")
	assert.Equal(t, "memory pids", cgroupFile(t, scope, "cgroup.subtree_control"))
	assert.Equal(t, "max", cgroupFile(t, scope, "memory.max"), "no limit on the scope")
	assert.Equal(t, "48", cgroupFile(t, filepath.Join(scope, "worker"), "pids.max"))
	assert.Equal(t, strconv.Itoa(256<<20), cgroupFile(t, filepath.Join(scope, "worker"), "memory.max"))
	assert.Equal(t, "max", cgroupFile(t, filepath.Join(scope, "supervisor"), "pids.max"))

	own, err := ownOOMScore()
	require.NoError(t, err)
	assert.Equal(t, strconv.Itoa(own), procFile(t, shimPID, "oom_score_adj"), "the shim keeps its score")
	for _, pid := range []int{worker, child} {
		assert.Equal(t, strconv.Itoa(workerOOMScore(own)), procFile(t, pid, "oom_score_adj"), "process %d", pid)
	}

	hits, err := memlimit.ScopePidsHits(scope)
	require.NoError(t, err)
	assert.Positive(t, hits)
	require.True(t, Alive(shimPID), "the shim outlived the storm")
	requireProcessKeepsRunning(t, worker)

	exit := waitExit(t, dir)
	assert.Equal(t, 0, exit.Code, "%+v", exit)
	assert.Positive(t, exit.PidsLimited)
	assert.True(t, exit.Reaped)
	requireProcessStopped(t, child)
	requireScopeEmpty(t, scope)
}

func waitExit(t *testing.T, dir string) Exit {
	t.Helper()
	var exit Exit
	require.Eventually(t, func() bool {
		var found bool
		exit, found, _ = ReadExit(dir)
		return found
	}, 20*time.Second, 20*time.Millisecond)
	assert.False(t, exit.Unconfirmed, "the shim wrote its exit")
	return exit
}

func requireScopeEmpty(t *testing.T, scope string) {
	t.Helper()
	require.Eventually(t, func() bool {
		empty, err := memlimit.ScopeEmpty(scope, 0)
		return err == nil && empty
	}, 5*time.Second, 20*time.Millisecond)
}

// Scenario (issue #2576 item 3, acceptance check 4 of its design): a worker's child allocates twice past its worker
// cgroup's memory.max. The kernel kills that child, and only it: the worker goes on, the shim with it, and the shim's
// exit, once the worker exits, counts the kill.
func TestARealSplitScopeKeepsItsShimThroughAWorkersOOMKill(t *testing.T) {
	dir, scope := startSplitShim(t, "hog-parent", memlimit.Limits{Memory: 256 << 20, Pids: 512})

	assert.Contains(t, waitFile(t, dir, "hog-killed"), "killed")
	shimPID, err := PID(dir)
	require.NoError(t, err)
	worker := recordedWorker(t, dir)
	requireProcessKeepsRunning(t, worker)
	require.True(t, Alive(shimPID))
	assert.Contains(t, cgroupFile(t, filepath.Join(scope, "supervisor"), "memory.events"), "oom_kill 0")

	exit := waitExit(t, dir)
	assert.Equal(t, 0, exit.Code, "%+v", exit)
	assert.Equal(t, int64(1), exit.OOMKills)
	requireScopeEmpty(t, scope)
}
