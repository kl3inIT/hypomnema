package memlimit

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Scenario: the workers' slice nests in the slice its name's dashes name, as systemd lays it out
// (systemd.slice(5)), which the shim's own cgroup shows (TestUnifiedPathIsTheCgroupV2Line).
func TestSlicePathNestsByDashes(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "hypomnema.slice/hypomnema-workers.slice", SlicePath(nodeproto.WorkerSlice))
	assert.Equal(t, "a.slice/a-b.slice/a-b-c.slice", SlicePath("a-b-c.slice"))
	assert.Equal(t, "solo.slice", SlicePath("solo.slice"))
}

// Scenario: the workers' slice's use now (issue #2287 part 5) is its cpu.stat usage_usec and its non-cache memory
// from memory.stat (inactive_anon + active_anon + unevictable), which a kernel before 5.19 has though it has no
// memory.peak. A slice systemd has not made yet holds nothing; one whose files do not read or lack a required field
// is an error, never a guess.
func TestSliceUsageReadsCPUAndMemoryNow(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "cpu.stat"),
		[]byte("usage_usec 1234567\nuser_usec 1000000\nsystem_usec 234567\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "memory.stat"),
		[]byte("inactive_anon 2147483648\nactive_anon 1073741824\nunevictable 0\n"), 0o600))

	cpu, memory, err := SliceUsage(dir)
	require.NoError(t, err)
	assert.Equal(t, int64(1234567), cpu)
	assert.Equal(t, int64(3<<30), memory)

	cpu, memory, err = SliceUsage(filepath.Join(dir, "not-yet.slice"))
	require.NoError(t, err)
	assert.Zero(t, cpu)
	assert.Zero(t, memory)

	require.NoError(t, os.WriteFile(filepath.Join(dir, "memory.stat"), []byte("inactive_anon 100\n"), 0o600))
	_, _, err = SliceUsage(dir)
	require.Error(t, err)

	require.NoError(t, os.Remove(filepath.Join(dir, "memory.stat")))
	_, _, err = SliceUsage(dir)
	require.Error(t, err)
}

// Scenario: page cache charged to the workers' slice stays in memory.current even after a worker exits, while host
// memory (Total − Available) leaves cache out. SliceUsage reports only non-cache memory (inactive_anon + active_anon +
// unevictable from memory.stat, as Koordinator's MemoryStatRaw.Usage does) so 13 GiB of file cache does not inflate
// workers' memory or clamp "Others" to 0 (issue #2287 part 5, review round 1).
func TestSliceUsageExcludesPageCache(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "cpu.stat"), []byte("usage_usec 9000\n"), 0o600))
	// 14 GiB memory.current = 1 GiB anon+unevictable + 13 GiB file cache.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "memory.current"), []byte("15032385536\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "memory.stat"), []byte(
		"anon 1048576000\n"+
			"file 13958643712\n"+
			"inactive_anon 734003200\n"+
			"active_anon 314572800\n"+
			"inactive_file 8589934592\n"+
			"active_file 5368709120\n"+
			"unevictable 25165824\n",
	), 0o600))

	cpu, memory, err := SliceUsage(dir)
	require.NoError(t, err)
	assert.Equal(t, int64(9000), cpu)
	assert.Equal(t, int64(1<<30), memory, "13 GiB page cache must be excluded from workers' memory")
}
