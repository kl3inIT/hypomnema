package shim

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/memlimit"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

type nopSyncWriter struct{}

func (nopSyncWriter) Write(p []byte) (int, error) { return len(p), nil }
func (nopSyncWriter) Sync() error                 { return nil }

// Scenario (issue #2287): shim.ended reports the peak working-set memory sampled while the worker ran (excluding
// page cache) together with cpu.stat read after the worker exits, and reports nil when no tracker is active.
// Not parallel: startWorker/stop.drain kills and reaps child processes of the test process on Linux.
func TestEndedReportsWorkingSetPeakAndCPUTime(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	assert.Nil(t, trackResources(false), "no tracker outside a memory scope")

	cgroupDir := t.TempDir()
	workDir := t.TempDir()

	writeMem := func(content string) {
		tmp := filepath.Join(cgroupDir, "memory.stat.tmp")
		require.NoError(t, os.WriteFile(tmp, []byte(content), 0o600))
		require.NoError(t, os.Rename(tmp, filepath.Join(cgroupDir, "memory.stat")))
	}

	writeMem("file 8589934592\ninactive_anon 104857600\nactive_anon 0\nunevictable 0\n")
	require.NoError(t, os.WriteFile(filepath.Join(cgroupDir, "cpu.stat"),
		[]byte("usage_usec 8000000\nuser_usec 6500000\nsystem_usec 1500000\n"), 0o600))

	cmd := exec.CommandContext(t.Context(), os.Args[0], "shim-test-worker", "orphan") //nolint:gosec // test binary
	cmd.Dir = workDir
	out, err := newOutput(cmd, nopSyncWriter{})
	require.NoError(t, err)

	stop, err := startWorker(cmd)
	out.started()
	require.NoError(t, err)
	t.Cleanup(stop.close)

	tracker := memlimit.StartResourceTracker(cgroupDir, 5*time.Millisecond)
	t.Cleanup(tracker.Stop)

	// Spike working-set to 512 MiB while the worker is alive, wait for the sampler to observe it, then drop to
	// 16 MiB before exit.
	writeMem("file 10737418240\ninactive_anon 314572800\nactive_anon 222298112\nunevictable 0\n")
	require.Eventually(t, func() bool {
		peak, ok := tracker.PeakBytes()
		return ok && peak == 536870912
	}, 2*time.Second, 5*time.Millisecond)
	writeMem("file 10737418240\ninactive_anon 16777216\nactive_anon 0\nunevictable 0\n")

	// Signal the worker to exit cleanly.
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "exit-orphan"), nil, 0o600))

	exit := ended(cmd, false, eventCount{}, eventCount{}, tracker, stop, out)
	assert.Equal(t, 0, exit.Code)
	assert.Equal(t, &nodeproto.Resources{
		MemoryPeakBytes: n(536870912),
		CPUUsec:         n(8000000),
		CPUUserUsec:     n(6500000),
		CPUSystemUsec:   n(1500000),
	}, exit.Resources)
}

// Not parallel: startWorker/stop.drain kills and reaps child processes of the test process on Linux.
func TestEndedWithNilTrackerLeavesResourcesNil(t *testing.T) {
	workDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "exit-orphan"), nil, 0o600))

	cmd := exec.CommandContext(t.Context(), os.Args[0], "shim-test-worker", "orphan") //nolint:gosec // test binary
	cmd.Dir = workDir
	out, err := newOutput(cmd, nopSyncWriter{})
	require.NoError(t, err)

	stop, err := startWorker(cmd)
	out.started()
	require.NoError(t, err)
	t.Cleanup(stop.close)

	exit := ended(cmd, false, eventCount{}, eventCount{}, nil, stop, out)
	assert.Equal(t, 0, exit.Code)
	assert.Nil(t, exit.Resources)
}

// Scenario (issue #2576): the worker's scope refused forks at its pids limit while it ran; its exit record says how
// many, counted from its start, as the kills for memory are. Not parallel: it starts and reaps a worker.
func TestEndedSaysTheForksItsScopeRefused(t *testing.T) {
	workDir := t.TempDir()
	events := filepath.Join(t.TempDir(), "pids.events")
	require.NoError(t, os.WriteFile(events, []byte("max 4\n"), 0o600))
	read := func() (int64, error) {
		raw, err := os.ReadFile(events) //nolint:gosec // the test's own file
		if err != nil {
			return 0, err
		}

		return memlimit.PidsHits(raw)
	}
	pids := countEvents(true, read)
	assert.Equal(t, eventCount{}, countEvents(false, read), "outside a scope nothing is counted")

	cmd := exec.CommandContext(t.Context(), os.Args[0], "shim-test-worker", "orphan") //nolint:gosec // test binary
	cmd.Dir = workDir
	out, err := newOutput(cmd, nopSyncWriter{})
	require.NoError(t, err)

	stop, err := startWorker(cmd)
	out.started()
	require.NoError(t, err)
	t.Cleanup(stop.close)

	require.NoError(t, os.WriteFile(events, []byte("max 71\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "exit-orphan"), nil, 0o600))

	exit := ended(cmd, false, eventCount{}, pids, nil, stop, out)
	assert.Equal(t, int64(67), exit.PidsLimited)
	assert.Zero(t, exit.OOMKills)
}
