package memlimit

import (
	"encoding/json"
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
)

// holderFixtureEnv names the run directory TestHolderFixture starts a holder in.
const holderFixtureEnv = "HYPOMNEMA_MEMLIMIT_HOLDER_FIXTURE_DIR"

// Scenario: a holder is started for an adopted worker. It runs on as a sleep after StartHolder returns, the record
// names it, and StopHolder stops it and forgets it.
func TestStartHolderKeepsARecordedHolderUntilStopped(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	h, err := StartHolder(dir)
	require.NoError(t, err)
	t.Cleanup(func() { StopHolder(dir) })

	assert.Eventually(t, func() bool {
		comm, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(h.PID), "comm"))
		return err == nil && strings.TrimSpace(string(comm)) == "sleep"
	}, 5*time.Second, 20*time.Millisecond, "the holder becomes a sleep")

	got, ok := readHolder(dir)
	require.True(t, ok, "the record names a live holder")
	assert.NotEmpty(t, h.BootID, "a new holder records the boot ID")
	assert.Equal(t, h, got)

	again, err := StartHolder(dir)
	require.NoError(t, err)
	assert.Equal(t, h, again, "a live recorded holder is reused")

	StopHolder(dir)
	assert.Eventually(t, func() bool { return !running(h) }, 5*time.Second, 20*time.Millisecond, "the holder stops")
	assert.NoFileExists(t, filepath.Join(dir, holderFile))
}

// Scenario: issue #1465. The daemon dies after it started a holder and before it recorded it. No later daemon can
// find that holder to stop it, so it must not outlive the daemon. The daemon runs in a child test binary, as
// os/exec's TestHelperProcess runs its helper. Its record is a FIFO: the child's first read of it finds no record,
// and its write then blocks, as no one reads it, so the child stays in that window until it is killed.
func TestAHolderDoesNotOutliveADaemonThatDiedBeforeRecordingIt(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	fifo := filepath.Join(dir, holderFile)
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))
	go func() {
		// Opening a FIFO to write waits for its reader: the child, looking for a holder an earlier daemon recorded.
		if f, err := os.OpenFile(fifo, os.O_WRONLY, 0); err == nil { //nolint:gosec // the test's own FIFO
			_, _ = f.WriteString("not a record")
			_ = f.Close()
		}
	}()
	t.Cleanup(func() {
		// A reader that comes and goes ends the open above if the child never read.
		if f, err := os.OpenFile(fifo, os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil { //nolint:gosec // the same
			_ = f.Close()
		}
	})

	args := []string{"-test.run=^TestHolderFixture$", "-test.count=1"}
	child := exec.Command(os.Args[0], args...) //nolint:gosec,noctx // the test binary, killed below
	child.Env = append(os.Environ(), holderFixtureEnv+"="+dir)
	var out strings.Builder
	child.Stdout, child.Stderr = &out, &out
	require.NoError(t, child.Start())
	exited := make(chan struct{})
	go func() {
		_ = child.Wait()
		close(exited)
	}()
	t.Cleanup(func() { _ = child.Process.Kill(); <-exited })

	var holder Holder
	require.Eventually(t, func() bool {
		holder = childOf(child.Process.Pid)
		return holder.PID > 0
	}, 20*time.Second, 20*time.Millisecond, "the child starts a holder: %s", out.String())
	t.Cleanup(func() {
		if running(holder) {
			_ = syscall.Kill(holder.PID, syscall.SIGKILL)
		}
	})

	require.NoError(t, child.Process.Kill())
	<-exited

	assert.Eventually(t, func() bool { return !running(holder) }, 5*time.Second, 20*time.Millisecond,
		"the unrecorded holder outlived the daemon that started it")
}

// Scenario (issue #1702): when StartHolder's all-clear write fails, it removes the holder record only if the file
// still names its own pid and start time, leaving a record written by another StartHolder untouched.
func TestRemoveHolderIfMatchOnlyRemovesMatchingRecord(t *testing.T) {
	t.Parallel()

	mine := Holder{PID: 4242, Start: 987654}
	writeRecord := func(t *testing.T, dir string, h Holder) string {
		t.Helper()

		raw, err := json.Marshal(h)
		require.NoError(t, err)

		path := filepath.Join(dir, holderFile)
		require.NoError(t, os.WriteFile(path, raw, 0o600))

		return path
	}

	t.Run("matching pid and start time is removed", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		path := writeRecord(t, dir, mine)

		removeHolderIfMatch(dir, mine)
		assert.NoFileExists(t, path)
	})

	t.Run("different pid is kept", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		other := Holder{PID: 9999, Start: 987654}
		path := writeRecord(t, dir, other)

		removeHolderIfMatch(dir, mine)
		assert.FileExists(t, path)

		raw, err := os.ReadFile(path) //nolint:gosec // the test's own temp dir
		require.NoError(t, err)

		var got Holder
		require.NoError(t, json.Unmarshal(raw, &got))
		assert.Equal(t, other, got)
	})

	t.Run("same pid with different start time is kept", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		reused := Holder{PID: mine.PID, Start: mine.Start + 1}
		path := writeRecord(t, dir, reused)

		removeHolderIfMatch(dir, mine)
		assert.FileExists(t, path)

		raw, err := os.ReadFile(path) //nolint:gosec // the test's own temp dir
		require.NoError(t, err)

		var got Holder
		require.NoError(t, json.Unmarshal(raw, &got))
		assert.Equal(t, reused, got)
	})

	t.Run("missing record is a no-op", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		removeHolderIfMatch(dir, mine)
		assert.NoFileExists(t, filepath.Join(dir, holderFile))
	})
}

// Scenario (issue #1741): StopHolder must not kill a live process whose PID and start ticks happen to match a
// scope-holder.json recorded in another boot; it only removes the stale record.
func TestStopHolderIgnoresRecordFromAnotherBoot(t *testing.T) {
	t.Parallel()

	cmd := exec.Command("sleep", "60") //nolint:noctx // killed in cleanup
	require.NoError(t, cmd.Start())
	go func() { _ = cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })

	start, err := startTime(cmd.Process.Pid)
	require.NoError(t, err)

	dir := t.TempDir()
	stale := Holder{PID: cmd.Process.Pid, Start: start, BootID: "00000000-0000-0000-0000-000000000000"}
	raw, err := json.Marshal(stale)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, holderFile), raw, 0o600))

	_, ok := readHolder(dir)
	assert.False(t, ok, "a record from another boot must not match a live process")

	StopHolder(dir)
	assert.NoFileExists(t, filepath.Join(dir, holderFile), "the stale record is still removed")
	assert.True(t, running(stale), "a process in the current boot must not be killed by a prior boot's record")
}

// TestHolderFixture is the daemon of TestAHolderDoesNotOutliveADaemonThatDiedBeforeRecordingIt: it starts a holder
// and blocks while it records it, until the parent kills it.
func TestHolderFixture(t *testing.T) {
	dir := os.Getenv(holderFixtureEnv)
	if dir == "" {
		t.Skip("the child of TestAHolderDoesNotOutliveADaemonThatDiedBeforeRecordingIt")
	}

	_, _ = StartHolder(dir)
	t.Fatal("the record's FIFO is read by no one, so StartHolder never returns")
}

// childOf is the first process found whose parent is pid, with its start time; zero when there is none.
func childOf(pid int) Holder {
	entries, _ := os.ReadDir("/proc")
	for _, entry := range entries {
		child, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}

		fields := statFields(child)
		if len(fields) < 20 || fields[1] != strconv.Itoa(pid) {
			continue
		}

		start, err := strconv.ParseUint(fields[19], 10, 64)
		if err == nil {
			return Holder{PID: child, Start: start}
		}
	}

	return Holder{}
}

// running reports whether the holder's process still runs: the same pid and start time, and not a zombie.
func running(h Holder) bool {
	fields := statFields(h.PID)

	return len(fields) >= 20 && fields[0] != "Z" && fields[19] == strconv.FormatUint(h.Start, 10)
}

// statFields is /proc/<pid>/stat from its third field, the state, on (proc(5)); nil when it cannot be read.
func statFields(pid int) []string {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return nil
	}

	end := strings.LastIndexByte(string(raw), ')')
	if end < 0 {
		return nil
	}

	return strings.Fields(string(raw)[end+1:])
}
