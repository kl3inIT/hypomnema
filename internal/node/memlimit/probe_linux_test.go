package memlimit

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// fakeSystemd puts systemd-run, systemctl and busctl on PATH, which the probe looks for; the commands themselves are run
// through the probe's run.
func fakeSystemd(t *testing.T) {
	t.Helper()

	dir := t.TempDir()
	for _, name := range []string{"systemd-run", "systemctl", "busctl"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"), 0o700)) //nolint:gosec // fixture
	}
	t.Setenv("PATH", dir)
}

// cgroupTree is a cgroup v2 root whose user manager for uid 1003 has these controllers.
func cgroupTree(t *testing.T, controllers string) string {
	t.Helper()

	root := t.TempDir()
	manager := filepath.Join(root, "user.slice", "user-1003.slice", "user@1003.service")
	require.NoError(t, os.MkdirAll(manager, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(root, "cgroup.controllers"), []byte("cpu io memory pids\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(manager, "cgroup.controllers"), []byte(controllers+"\n"), 0o600))

	return root
}

func noRun(t *testing.T) func(context.Context, ...string) ([]byte, error) {
	t.Helper()

	return func(context.Context, ...string) ([]byte, error) {
		t.Fatal("nothing is started when the probe already knows")

		return nil, nil
	}
}

// Scenario: a node whose machine cannot limit its workers' memory runs them as before, and says why: no systemd,
// no cgroup v2, no user manager, a user manager that does not delegate memory, or a scope that cannot start
// (issue #1313 row 6).
func TestProbeSaysWhyMemoryCannotBeLimited(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	l := probe(t.Context(), cgroupTree(t, "cpu memory pids"), 1003, noRun(t), noSplit(t))
	assert.False(t, l.On())
	assert.Contains(t, l.Reason, "no systemd")

	fakeSystemd(t)

	l = probe(t.Context(), t.TempDir(), 1003, noRun(t), noSplit(t))
	assert.False(t, l.On())
	assert.Contains(t, l.Reason, "cgroup v2 is not mounted")

	l = probe(t.Context(), cgroupTree(t, "cpu memory pids"), 1002, noRun(t), noSplit(t))
	assert.False(t, l.On())
	assert.Contains(t, l.Reason, "no systemd user manager runs for this user (user@1002.service)")

	l = probe(t.Context(), cgroupTree(t, "cpu pids"), 1003, noRun(t), noSplit(t))
	assert.False(t, l.On())
	assert.Equal(t, "the systemd user manager does not delegate the memory controller (user@1003.service has: cpu pids)",
		l.Reason)

	l = probe(t.Context(), cgroupTree(t, "cpu memory pids"), 1003, func(context.Context, ...string) ([]byte, error) {
		return []byte("Failed to connect to bus: No medium found\n"), errors.New("exit status 1")
	}, noSplit(t))
	assert.False(t, l.On())
	assert.Equal(t, "no scope could be started in hypomnema-workers.slice: Failed to connect to bus: No medium found",
		l.Reason)
}

// Scenario: where the user manager delegates memory and a scope starts, the workers run in the slice; a manager
// before systemd 253, which refuses OOMPolicy= for a scope, runs them without it.
func TestProbeFindsTheLimitAndTheOOMPolicy(t *testing.T) {
	fakeSystemd(t)

	var tried [][]string

	record := func(_ context.Context, argv ...string) ([]byte, error) {
		tried = append(tried, argv)

		return nil, nil
	}

	root := cgroupTree(t, "cpu memory pids")
	l := probe(t.Context(), root, 1003, record, splits(nil))
	require.True(t, l.On(), l.Reason)
	assert.True(t, l.OOMPolicy)
	assert.Equal(t, filepath.Join(root, "user.slice/user-1003.slice/user@1003.service/hypomnema.slice/"+
		"hypomnema-workers.slice"), l.Slice)
	require.Len(t, tried, 1)
	assert.Contains(t, tried[0], "--slice=hypomnema-workers.slice")
	assert.Equal(t, "true", tried[0][len(tried[0])-1])

	l = probe(t.Context(), cgroupTree(t, "memory pids"), 1003, func(_ context.Context, argv ...string) ([]byte, error) {
		if strings.Contains(strings.Join(argv, " "), "--property=OOMPolicy") {
			return []byte("Unknown assignment: OOMPolicy=continue\n"), errors.New("exit status 1")
		}

		return nil, nil
	}, splits(nil))
	require.True(t, l.On(), l.Reason)
	assert.False(t, l.OOMPolicy)
}

// Scenario (issue #2576 item 3): the probe splits a delegated scope as a shim would. Where that works the workers'
// scopes are split; where it fails they run flat, as before, and the node says why.
func TestProbeSplitsAScopeOnlyWhereItCan(t *testing.T) {
	fakeSystemd(t)

	record := func(context.Context, ...string) ([]byte, error) { return nil, nil }

	var asked Limit
	l := probe(t.Context(), cgroupTree(t, "memory pids"), 1003, record, func(_ context.Context, l Limit) error {
		asked = l

		return nil
	})
	require.True(t, l.On(), l.Reason)
	assert.True(t, l.Split)
	assert.Empty(t, l.SplitReason)
	assert.True(t, asked.Split, "the probe's scope is delegated as a worker's would be")
	assert.Contains(t, asked.Scope("dsp_1", Limits{}), "--property=Delegate=memory pids")

	l = probe(t.Context(), cgroupTree(t, "memory pids"), 1003, record,
		splits(errors.New("writing +memory +pids to cgroup.subtree_control: device or resource busy")))
	require.True(t, l.On(), "a scope that cannot be split still limits the worker, flat")
	assert.False(t, l.Split)
	assert.Equal(t, "a worker's scope could not be split: writing +memory +pids to cgroup.subtree_control: "+
		"device or resource busy", l.SplitReason)
}

func noSplit(t *testing.T) func(context.Context, Limit) error {
	t.Helper()

	return func(context.Context, Limit) error {
		t.Fatal("no scope is split when the probe already knows")

		return nil
	}
}

func splits(err error) func(context.Context, Limit) error {
	return func(context.Context, Limit) error { return err }
}

// Scenario (issue #2576 item 3): before Linux 6.12 a refused fork counts only in the cgroup of the process that forked,
// so a split scope's own pids.events says 0 while its worker's says the hits; the scope's hits are the larger. A flat
// scope has no worker's cgroup.
func TestScopePidsHitsReadsASplitScopesWorker(t *testing.T) {
	t.Parallel()

	scope := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(scope, "pids.events"), []byte("max 0\n"), 0o600))
	n, err := ScopePidsHits(scope)
	require.NoError(t, err)
	assert.Zero(t, n, "flat")

	require.NoError(t, os.Mkdir(filepath.Join(scope, WorkerCgroup), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(scope, WorkerCgroup, "pids.events"), []byte("max 71\n"), 0o600))
	n, err = ScopePidsHits(scope)
	require.NoError(t, err)
	assert.Equal(t, int64(71), n)
}

// Scenario: the shim finds its own cgroup in /proc/self/cgroup's cgroup v2 line.
func TestUnifiedPathIsTheCgroupV2Line(t *testing.T) {
	t.Parallel()

	path, err := unifiedPath([]byte(
		"0::/user.slice/user-1003.slice/user@1003.service/hypomnema.slice/hypomnema-workers.slice/" +
			"hypomnema-worker-dsp_1.scope\n"))
	require.NoError(t, err)
	assert.Equal(t, "/user.slice/user-1003.slice/user@1003.service/hypomnema.slice/hypomnema-workers.slice/"+
		"hypomnema-worker-dsp_1.scope", path)

	_, err = unifiedPath([]byte("12:memory:/user.slice\n"))
	require.Error(t, err, "cgroup v1 only")
}

// Scenario: on a machine whose user manager delegates memory, a real scope in a slice of 32 MiB keeps its shell
// after the kernel kills a process that allocates past it, and the shell reads the kill in its own memory.events.
// It runs only when HYPOMNEMA_TEST_SYSTEMD_SCOPE is set: it starts a transient unit of the user's systemd.
func TestARealScopeCountsAnOOMKill(t *testing.T) {
	if os.Getenv("HYPOMNEMA_TEST_SYSTEMD_SCOPE") == "" {
		t.Skip("set HYPOMNEMA_TEST_SYSTEMD_SCOPE=1 to start a real systemd scope")
	}

	l := Probe(t.Context())
	require.True(t, l.On(), l.Reason)
	// A flat scope, as on a node whose probe could not split one: the limit is the scope's own.
	l.Split = false

	exe, err := os.Executable()
	require.NoError(t, err)

	argv := append(l.Scope("test-"+filepath.Base(t.TempDir()), Limits{Memory: 32 << 20}), exe,
		"-test.run=^TestOOMKillHelper$")
	cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...) //nolint:gosec // the test binary
	cmd.Env = append(os.Environ(), "HYPOMNEMA_OOM_HELPER=1")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	assert.Contains(t, string(out), "oom_kills=1")
}

// Scenario (issue #2576 item 3): on a machine whose user manager delegates memory and pids, the probe splits a real
// delegated scope as a shim would, and the workers' scopes are then split. It runs only when
// HYPOMNEMA_TEST_SYSTEMD_SCOPE is set: it starts a transient unit of the user's systemd.
func TestARealProbeSplitsAScope(t *testing.T) {
	if os.Getenv("HYPOMNEMA_TEST_SYSTEMD_SCOPE") == "" {
		t.Skip("set HYPOMNEMA_TEST_SYSTEMD_SCOPE=1 to start a real systemd scope")
	}

	l := Probe(t.Context())
	require.True(t, l.On(), l.Reason)
	assert.True(t, l.Split, l.SplitReason)
}

// TestOOMKillHelper runs inside the scope: a child allocates past the scope's 32 MiB, and this process, which
// survives it, reads its scope's count.
func TestOOMKillHelper(t *testing.T) {
	if os.Getenv("HYPOMNEMA_OOM_HELPER") == "" {
		t.Skip("run by TestARealScopeCountsAnOOMKill")
	}

	if os.Getenv("HYPOMNEMA_OOM_HELPER") == "child" {
		b := make([]byte, 256<<20)
		for i := range b {
			b[i] = 1
		}

		return
	}

	exe, err := os.Executable()
	require.NoError(t, err)

	child := exec.CommandContext(t.Context(), exe, "-test.run=^TestOOMKillHelper$") //nolint:gosec // the test binary
	child.Env = append(os.Environ(), "HYPOMNEMA_OOM_HELPER=child")
	require.Error(t, child.Run(), "the child is killed")

	n, err := OwnOOMKills()
	require.NoError(t, err)
	t.Logf("oom_kills=%d", n)
	_, _ = os.Stdout.WriteString("oom_kills=" + strconv.FormatInt(n, 10) + "\n") // read by the parent test
}

// Scenario (N4 of the joint design for issues #1546 and #1548): the scope a stop kills is found by its unit's name in
// the user's manager, and only an active one that is the Dispatch's own in the workers' slice, as t3code's
// AgentScope.kill finds it. The manager here is a stand-in that prints what systemctl show prints.
func TestScopeDirIsTheDispatchsActiveScope(t *testing.T) {
	t.Parallel()

	slice := "/user.slice/user-1000.slice/user@1000.service/hypomnema.slice/hypomnema-workers.slice"
	for _, tc := range []struct {
		name, shown, want string
	}{
		{name: "active", shown: "ActiveState=active\nControlGroup=" + slice + "/hypomnema-worker-dsp_1.scope\n",
			want: cgroupRoot + slice + "/hypomnema-worker-dsp_1.scope"},
		{name: "inactive", shown: "ActiveState=inactive\nControlGroup=\n"},
		{name: "in another cgroup", shown: "ActiveState=active\nControlGroup=/user.slice/hypomnema-worker-dsp_1.scope\n"},
		{name: "with no cgroup", shown: "ActiveState=active\nControlGroup=\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			systemctl := filepath.Join(t.TempDir(), "systemctl")
			args := systemctl + ".args"
			shown := strings.ReplaceAll(tc.shown, "\n", `\n`)
			script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + args + "\nprintf '" + shown + "'\n"
			// Written with forks held off, so a parallel test's fork cannot keep it busy (golang/go#22315).
			require.NoError(t, platform.WriteExecutable(systemctl, script))

			dir, err := Limit{SystemdRun: "systemd-run", Systemctl: systemctl}.ScopeDir(t.Context(), "dsp_1")
			if tc.want == "" {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.want, dir)

			raw, err := os.ReadFile(args) //nolint:gosec // the stand-in's own record
			require.NoError(t, err)
			assert.Equal(t, "--user\nshow\nhypomnema-worker-dsp_1.scope\n--property=ActiveState,ControlGroup\n", string(raw))
		})
	}

	_, err := Limit{}.ScopeDir(t.Context(), "dsp_1")
	require.Error(t, err, "a node without scopes has none")
}

// Scenario (N3 (b) and N4): on a machine whose user manager delegates memory, a real scope of the test's own in the
// workers' slice is found by its name, holds a live process, is killed with cgroup.kill, and is then empty. It runs
// only when HYPOMNEMA_TEST_SYSTEMD_SCOPE is set: it starts a transient unit of the user's systemd.
func TestARealScopeIsKilledAndThenEmpty(t *testing.T) {
	if os.Getenv("HYPOMNEMA_TEST_SYSTEMD_SCOPE") == "" {
		t.Skip("set HYPOMNEMA_TEST_SYSTEMD_SCOPE=1 to start a real systemd scope")
	}

	l := Probe(t.Context())
	require.True(t, l.On(), l.Reason)

	id := "test-" + filepath.Base(t.TempDir())
	argv := append(l.Scope(id, Limits{}), "sleep", "60")
	cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...) //nolint:gosec // the test's own scope
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill() })

	var dir string
	require.Eventually(t, func() bool {
		var err error
		dir, err = l.ScopeDir(t.Context(), id)

		return err == nil
	}, 10*time.Second, 50*time.Millisecond)
	assert.True(t, OwnScope(dir, id))
	empty, err := ScopeEmpty(dir, 0)
	require.NoError(t, err)
	require.False(t, empty)

	require.NoError(t, KillScope(dir))

	require.Error(t, cmd.Wait(), "the scope's process was killed")
	require.Eventually(t, func() bool {
		empty, err := ScopeEmpty(dir, 0)

		return err == nil && empty
	}, 10*time.Second, 50*time.Millisecond)
}
