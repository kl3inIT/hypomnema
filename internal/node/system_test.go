package node

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Scenario: the node describes the machine it runs on. The platform is the
// binary's, and the sizes are read from the machine: memory, and the volume
// that holds the worktree root.
func TestDetectSystemReadsTheMachine(t *testing.T) {
	t.Parallel()

	got := DetectSystem(t.Context(), t.TempDir())

	assert.Equal(t, runtime.GOOS, got.OS)
	assert.Equal(t, runtime.GOARCH, got.Arch)
	assert.Positive(t, got.CPUs)
	assert.Positive(t, got.MemoryBytes)
	assert.Positive(t, got.DiskBytes)
}

// Scenario: the node measures the machine for a heartbeat. Memory and the
// worktree volume are in use, and the CPU share is a percentage.
func TestMeasureSystemReadsTheMachinesLoad(t *testing.T) {
	t.Parallel()

	got := MeasureSystem(t.Context(), t.TempDir())

	if assert.NotNil(t, got) {
		assert.Positive(t, got.MemoryUsedBytes)
		assert.Positive(t, got.DiskUsedBytes)
		assert.GreaterOrEqual(t, got.CPUPercent, 0.0)
		assert.LessOrEqual(t, got.CPUPercent, 100.0)
	}
}

// Scenario: a machine that has run no Task yet, so its worktree root is not
// made. The node still reports the disk the root will be on, in its hello and
// in each heartbeat.
func TestDiskIsReadBeforeTheWorktreeRootExists(t *testing.T) {
	t.Parallel()

	root := filepath.Join(t.TempDir(), "not", "made", "yet")

	assert.Positive(t, DetectSystem(t.Context(), root).DiskBytes)

	if got := MeasureSystem(t.Context(), root); assert.NotNil(t, got) {
		assert.Positive(t, got.DiskUsedBytes)
	}
}

// Scenario: each heartbeat says what the node's workers use together, from their slice (issue #2287 part 5): its
// memory now, and from the second heartbeat its CPU since the one before as a share of all CPUs. A node whose workers
// run outside a slice says nothing of them.
func TestWorkersMeterReadsTheSlice(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	write := func(usec string) {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "cpu.stat"), []byte("usage_usec "+usec+"\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "memory.stat"),
			[]byte("inactive_anon 1073741824\nactive_anon 0\nunevictable 0\n"), 0o600))
	}

	at := time.Unix(1000, 0)
	m := &WorkersMeter{Dir: dir, CPUs: 4, Now: func() time.Time { return at }}

	write("5000000")
	first := &nodeproto.SystemStats{}
	m.Measure(first)
	require.NotNil(t, first.WorkersMemoryBytes)
	assert.Equal(t, int64(1<<30), *first.WorkersMemoryBytes)
	assert.Nil(t, first.WorkersCPUPercent, "nothing to compare with yet")

	// 10 s on 4 CPUs is 40 s of CPU; the workers used 10 s of it.
	at = at.Add(10 * time.Second)
	write("15000000")
	second := &nodeproto.SystemStats{}
	m.Measure(second)
	require.NotNil(t, second.WorkersCPUPercent)
	assert.InDelta(t, 25.0, *second.WorkersCPUPercent, 1e-9)

	none := &nodeproto.SystemStats{}
	(&WorkersMeter{CPUs: 4}).Measure(none)
	assert.Nil(t, none.WorkersCPUPercent)
	assert.Nil(t, none.WorkersMemoryBytes)
}

// Scenario: when the workers' slice holds more page cache (13 GiB) than the host's non-cache memory use (4 GiB),
// WorkersMeter reports only the slice's non-cache memory (1 GiB), so host minus workers stays 3 GiB instead of
// clamping to 0 and inflating placement load (issue #2287 part 5, review round 1).
func TestWorkersMeterExcludesPageCache(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "cpu.stat"), []byte("usage_usec 5000000\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "memory.current"), []byte("15032385536\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "memory.stat"), []byte(
		"file 13958643712\n"+
			"inactive_anon 734003200\n"+
			"active_anon 314572800\n"+
			"inactive_file 8589934592\n"+
			"active_file 5368709120\n"+
			"unevictable 25165824\n",
	), 0o600))

	st := &nodeproto.SystemStats{MemoryUsedBytes: 4 << 30}
	(&WorkersMeter{Dir: dir, CPUs: 4}).Measure(st)
	require.NotNil(t, st.WorkersMemoryBytes)
	assert.Equal(t, int64(1<<30), *st.WorkersMemoryBytes)
	assert.Equal(t, int64(3<<30), st.MemoryUsedBytes-*st.WorkersMemoryBytes)
}
