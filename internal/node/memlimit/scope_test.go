package memlimit

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Scenario (issues #1546 and #1548, N3 and N4 of the joint design): only the Dispatch's own scope in the workers'
// slice is a scope a stop may kill or take as proof.
func TestOwnScopeIsTheDispatchsScopeInTheSlice(t *testing.T) {
	t.Parallel()

	slice := "/sys/fs/cgroup/user.slice/user-1000.slice/user@1000.service/hypomnema.slice/" + nodeproto.WorkerSlice
	assert.True(t, OwnScope(slice+"/hypomnema-worker-dsp_1.scope", "dsp_1"))
	assert.False(t, OwnScope(slice+"/hypomnema-worker-dsp_2.scope", "dsp_1"), "another Dispatch's")
	assert.False(t, OwnScope("/sys/fs/cgroup/user.slice/hypomnema-worker-dsp_1.scope", "dsp_1"), "outside the slice")
	assert.False(t, OwnScope(slice, "dsp_1"), "the slice itself")
	assert.False(t, OwnScope("", "dsp_1"))
}

// Scenario (N3 (b)): a scope is empty when the kernel says no live process is in it or under it, when it is gone,
// or when only an adopted worker's holder is left in its subtree. Anything else, or what cannot be read, is not
// empty. The cgroups are directories made by the test, with the kernel's file names.
func TestScopeEmptyReadsTheWholeSubtree(t *testing.T) {
	t.Parallel()

	const holder = 77
	for _, tc := range []struct {
		name   string
		files  map[string]string
		holder int
		empty  bool
		fails  bool
	}{
		{name: "not populated", files: map[string]string{"cgroup.events": "populated 0\nfrozen 0\n"}, empty: true},
		{name: "gone", files: nil, empty: true},
		{name: "only the holder", holder: holder, empty: true, files: map[string]string{
			"cgroup.events": "populated 1\n", "cgroup.procs": "77\n", "child/cgroup.procs": "",
		}},
		{name: "a process in a child cgroup", holder: holder, files: map[string]string{
			"cgroup.events": "populated 1\n", "cgroup.procs": "77\n", "child/cgroup.procs": "4242\n",
		}},
		{name: "populated, no holder", files: map[string]string{"cgroup.events": "populated 1\n", "cgroup.procs": "77\n"}},
		{name: "no events in a directory that is there", files: map[string]string{"cgroup.procs": ""}, fails: true},
		{name: "an unreadable count", files: map[string]string{"cgroup.events": "frozen 0\n"}, fails: true},
		{name: "a child's procs unreadable", holder: holder, fails: true, files: map[string]string{
			"cgroup.events": "populated 1\n", "cgroup.procs": "77\n", "child/cgroup.events": "populated 1\n",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := filepath.Join(t.TempDir(), "hypomnema-worker-dsp_1.scope")
			for name, content := range tc.files {
				path := filepath.Join(dir, name)
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
				require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
			}

			empty, err := ScopeEmpty(dir, tc.holder)
			assert.Equal(t, tc.empty, empty)
			if tc.fails {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

// Scenario (issue #2287): what a worker's scope uses is read from its cgroup's memory.stat (working-set:
// inactive_anon + active_anon + unevictable, excluding reclaimable page cache, working on Linux 5.15 too) and
// cpu.stat. A file that is missing or cannot be parsed leaves its values out, never a guess; a scope where nothing
// can be read gives nil.
func TestScopeResourcesReadsWorkingSetAndCPUTime(t *testing.T) {
	t.Parallel()

	n := func(v int64) *int64 { return &v }
	memStat := "anon 2899102720\nfile 8589934592\ninactive_anon 2000000000\nactive_anon 899000000\nunevictable 102720\n"
	cpuStat := "usage_usec 9123456\nuser_usec 7000000\nsystem_usec 2123456\nnr_periods 0\nnr_throttled 0\n" +
		"throttled_usec 0\n"
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  *nodeproto.Resources
	}{
		{name: "working-set excludes page cache and keeps cpu.stat",
			files: map[string]string{"memory.stat": memStat, "memory.peak": "9999999999\n", "cpu.stat": cpuStat},
			want: &nodeproto.Resources{
				MemoryPeakBytes: n(2899102720), CPUUsec: n(9123456), CPUUserUsec: n(7000000), CPUSystemUsec: n(2123456),
			}},
		{name: "no memory.stat leaves memory nil and keeps cpu.stat",
			files: map[string]string{"cpu.stat": cpuStat},
			want:  &nodeproto.Resources{CPUUsec: n(9123456), CPUUserUsec: n(7000000), CPUSystemUsec: n(2123456)}},
		{name: "incomplete memory.stat is ignored",
			files: map[string]string{"memory.stat": "inactive_anon 100\nactive_anon 200\n"}},
		{name: "zero working-set is recorded as 0",
			files: map[string]string{"memory.stat": "inactive_anon 0\nactive_anon 0\nunevictable 0\nfile 4096\n"},
			want:  &nodeproto.Resources{MemoryPeakBytes: n(0)}},
		{name: "no cgroup", files: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := filepath.Join(t.TempDir(), "hypomnema-worker-dsp_1.scope")
			require.NoError(t, os.MkdirAll(dir, 0o700))
			for name, content := range tc.files {
				require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
			}

			assert.Equal(t, tc.want, ScopeResources(dir))
		})
	}
}

// Scenario (issue #2287): ResourceTracker periodically samples working-set memory (inactive_anon + active_anon +
// unevictable from memory.stat, excluding page cache) while a worker runs, and returns the peak observed working-set
// alongside cumulative cpu.stat on Finish — even after memory drops before exit.
func TestResourceTrackerRecordsWorkingSetPeak(t *testing.T) {
	t.Parallel()

	// The tracker only starts on Linux (TrackOwnResources is nil elsewhere); on Windows renaming memory.stat onto the
	// file the tracker has open fails, so the test would race its read. Refs #2608.
	if runtime.GOOS != "linux" {
		t.Skip("ResourceTracker runs only on Linux; the rename races the tracker's open handle on Windows (#2608)")
	}

	n := func(v int64) *int64 { return &v }
	cpuStat := "usage_usec 5000000\nuser_usec 4000000\nsystem_usec 1000000\n"

	writeMem := func(t *testing.T, dir string, inactiveAnon, activeAnon, unevictable, file int64) {
		t.Helper()
		content := "file " + strconv.FormatInt(file, 10) + "\n" +
			"inactive_anon " + strconv.FormatInt(inactiveAnon, 10) + "\n" +
			"active_anon " + strconv.FormatInt(activeAnon, 10) + "\n" +
			"unevictable " + strconv.FormatInt(unevictable, 10) + "\n"
		tmp := filepath.Join(dir, "memory.stat.tmp")
		require.NoError(t, os.WriteFile(tmp, []byte(content), 0o600))
		require.NoError(t, os.Rename(tmp, filepath.Join(dir, "memory.stat")))
	}

	t.Run("captures mid-run spike after memory drops and ignores page cache", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		writeMem(t, dir, 50<<20, 50<<20, 0, 10<<30) // 100 MiB working-set, 10 GiB page cache
		require.NoError(t, os.WriteFile(filepath.Join(dir, "cpu.stat"), []byte(cpuStat), 0o600))

		tracker := StartResourceTracker(dir, 5*time.Millisecond)
		t.Cleanup(tracker.Stop)

		// Spike to 600 MiB working-set while the worker runs.
		const peak = int64(600 << 20)
		writeMem(t, dir, 400<<20, 199<<20, 1<<20, 5<<30)
		require.Eventually(t, func() bool {
			tracker.mu.Lock()
			defer tracker.mu.Unlock()
			return tracker.hasPeak && tracker.peak == peak
		}, 2*time.Second, 5*time.Millisecond)

		// Drop back down to 20 MiB before the worker exits (as happens when the worker process terminates).
		writeMem(t, dir, 10<<20, 10<<20, 0, 20<<30)

		got := tracker.Finish()
		assert.Equal(t, &nodeproto.Resources{
			MemoryPeakBytes: n(peak),
			CPUUsec:         n(5000000),
			CPUUserUsec:     n(4000000),
			CPUSystemUsec:   n(1000000),
		}, got)

		// Repeated Stop calls after Finish are safe no-ops.
		tracker.Stop()
	})

	t.Run("preserves peak if memory.stat vanishes at exit", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		writeMem(t, dir, 200<<20, 100<<20, 0, 0)
		tracker := StartResourceTracker(dir, time.Hour) // initial synchronous sample only
		t.Cleanup(tracker.Stop)

		require.NoError(t, os.Remove(filepath.Join(dir, "memory.stat")))
		got := tracker.Finish()
		assert.Equal(t, &nodeproto.Resources{MemoryPeakBytes: n(300 << 20)}, got)
	})

	t.Run("missing memory.stat leaves memory nil and returns cpu.stat", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "cpu.stat"), []byte(cpuStat), 0o600))

		tracker := StartResourceTracker(dir, 5*time.Millisecond)
		t.Cleanup(tracker.Stop)

		got := tracker.Finish()
		assert.Equal(t, &nodeproto.Resources{
			CPUUsec: n(5000000), CPUUserUsec: n(4000000), CPUSystemUsec: n(1000000),
		}, got)
	})

	t.Run("nil tracker is a safe no-op", func(t *testing.T) {
		t.Parallel()

		var tracker *ResourceTracker
		tracker.Stop()
		assert.Nil(t, tracker.Finish())
	})
}
