package node

import (
	"context"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/memlimit"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// DetectSystem describes the machine for the node's hello: its platform, its
// CPUs, its memory and the size of the volume that holds worktreeRoot
// (gopsutil, as Nezha's and Beszel's agents). What cannot be read stays zero.
func DetectSystem(ctx context.Context, worktreeRoot string) nodeproto.SystemInfo {
	out := nodeproto.SystemInfo{OS: runtime.GOOS, Arch: runtime.GOARCH, CPUs: runtime.NumCPU()}

	if m, err := mem.VirtualMemoryWithContext(ctx); err == nil {
		out.MemoryBytes = clampInt64(m.Total)
	}

	if d, err := disk.UsageWithContext(ctx, diskguard.ExistingDir(worktreeRoot)); err == nil {
		out.DiskBytes = clampInt64(d.Total)
	}

	return out
}

// MeasureSystem is the machine's load for one heartbeat: CPU in use since the
// call before, memory in use, the worktree volume's use and the one-minute
// load average. What cannot be read stays zero; nil when nothing can.
func MeasureSystem(ctx context.Context, worktreeRoot string) *nodeproto.SystemStats {
	out := nodeproto.SystemStats{}
	read := false

	// An interval of zero compares with the call before, so it never blocks the heartbeat.
	if p, err := cpu.PercentWithContext(ctx, 0, false); err == nil && len(p) == 1 {
		out.CPUPercent = min(max(p[0], 0), 100)
		read = true
	}

	if m, err := mem.VirtualMemoryWithContext(ctx); err == nil {
		out.MemoryUsedBytes = clampInt64(m.Used)
		read = true
	}

	if d, err := disk.UsageWithContext(ctx, diskguard.ExistingDir(worktreeRoot)); err == nil {
		out.DiskUsedBytes = clampInt64(d.Used)
		read = true
	}

	if l, err := load.AvgWithContext(ctx); err == nil {
		out.Load1 = max(l.Load1, 0)
	}

	out.GPUs = MeasureGPUs(ctx)

	if !read {
		return nil
	}

	return &out
}

// WorkersMeter adds to each heartbeat's measurement what the node's workers use together, read from their slice's
// cgroup (issue #2287 part 5), so the control plane tells its own workers apart from the machine's other processes,
// as koordlet reports pods' use beside the node's. A node whose workers run outside a slice (no systemd, macOS,
// Windows) has no Dir and says nothing of them.
type WorkersMeter struct {
	// Dir is the slice's cgroup directory; CPUs the machine's CPUs.
	Dir  string
	CPUs int
	// Now is the clock; nil: time.Now.
	Now func() time.Time

	mu       sync.Mutex
	lastUsec int64
	lastAt   time.Time
}

// Measure adds the workers' memory in use and, from the second call, their CPU since the call before as a share of
// all CPUs; nothing when the slice cannot be read.
func (m *WorkersMeter) Measure(st *nodeproto.SystemStats) {
	if m == nil || m.Dir == "" || st == nil || m.CPUs <= 0 {
		return
	}

	usec, memory, err := memlimit.SliceUsage(m.Dir)
	if err != nil {
		return
	}

	now := time.Now
	if m.Now != nil {
		now = m.Now
	}

	at := now()

	m.mu.Lock()
	defer m.mu.Unlock()

	st.WorkersMemoryBytes = &memory

	// A slice made again starts its count at 0 again: that heartbeat says no CPU.
	if wall := at.Sub(m.lastAt).Microseconds(); !m.lastAt.IsZero() && wall > 0 && usec >= m.lastUsec {
		cpu := min(float64(usec-m.lastUsec)/float64(wall*int64(m.CPUs))*100, 100)
		st.WorkersCPUPercent = &cpu
	}

	m.lastUsec, m.lastAt = usec, at
}

func clampInt64(v uint64) int64 {
	const maxInt64 = 1<<63 - 1
	if v > maxInt64 {
		return maxInt64
	}

	return int64(v)
}

// kvmDevice is the device an Android emulator needs on Linux; `-accel off` "is not supported and is very slow"
// (developer.android.com/studio/run/emulator-commandline).
const kvmDevice = "/dev/kvm"

// CanUseKVM says whether this user can read and write /dev/kvm now, as the node says at each hello (issue #417).
// Opening the device makes no virtual machine; elsewhere than on Linux the open fails, and the answer is no.
func CanUseKVM() bool {
	f, err := os.OpenFile(kvmDevice, os.O_RDWR, 0)
	if err != nil {
		return false
	}

	_ = f.Close()

	return true
}
