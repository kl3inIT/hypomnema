package orchestration

import (
	"database/sql"
	"encoding/json"
	"math"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// Placement by measured load (issue #2287 part 5), as Koordinator's LoadAware filter: per node, for CPU and memory,
//
//	others  = max(hostUsed − workers, 0)
//	pending = Σ over workers made since the node's last stats less StatsWindow: request × estimate factor
//	used    = others + workers + pending
//
// and a new worker goes there only while used + its request × factor ≤ threshold × allocatable. hostUsed and workers
// are the averages of the node's heartbeats of the last StatsWindow; workers is 0 for a node that does not measure
// its workers, whose use is then all in others: used is the same.

// loadSample is one heartbeat's measurement, as nodes.recent_stats keeps it.
type loadSample struct {
	At                 int64    `json:"at"`
	CPUPercent         float64  `json:"cpu"`
	MemoryBytes        int64    `json:"mem"`
	WorkersCPUPercent  *float64 `json:"workers_cpu,omitempty"`
	WorkersMemoryBytes *int64   `json:"workers_mem,omitempty"`
}

// maxRecentStats bounds what one node keeps, whatever its heartbeats' pace: 6 heartbeats fill StatsWindow at
// nodeproto.HeartbeatEvery.
const maxRecentStats = 32

// recentOf is a node's kept heartbeats, oldest first; none when it kept none or they do not decode.
func recentOf(row store.Node) []loadSample {
	var out []loadSample
	if row.RecentStats.Valid {
		if err := json.Unmarshal([]byte(row.RecentStats.String), &out); err != nil {
			return nil
		}
	}

	return out
}

// withSample is the kept heartbeats with a new one, less those StatsWindow or more older than it.
func withSample(recent []loadSample, s loadSample) []loadSample {
	out := make([]loadSample, 0, len(recent)+1)
	for _, r := range recent {
		if inWindow(r.At, s.At) {
			out = append(out, r)
		}
	}

	out = append(out, s)
	if len(out) > maxRecentStats {
		out = out[len(out)-maxRecentStats:]
	}

	return out
}

// inWindow reports whether a time is within StatsWindow before the node's last stats, as Koordinator's
// updateTime.Add(-reportInterval).Before(t) (loadaware/pod_assign_cache.go:638-642).
func inWindow(at, statsAt int64) bool { return at > statsAt-StatsWindow.Milliseconds() }

// usage is CPU in millicores and memory in bytes, measured or estimated.
type usage struct{ cpuMillis, memoryBytes float64 }

func (u usage) plus(o usage) usage {
	return usage{cpuMillis: u.cpuMillis + o.cpuMillis, memoryBytes: u.memoryBytes + o.memoryBytes}
}

// estimate is what a worker not yet measured counts for: its request times Koordinator's factors.
func estimate(r request) usage {
	return usage{
		cpuMillis:   float64(r.cpuMillis) * EstimateCPUPercent / 100,
		memoryBytes: float64(r.memoryBytes) * EstimateMemoryPercent / 100,
	}
}

// measuredLoad is a node's average host use and its workers' over its kept heartbeats, the latest stats alone for a
// node that kept none yet; ok is false for one that never measured or never said its CPUs.
func (n *nodeLoad) measuredLoad() (host, workers usage, ok bool) {
	if !n.row.StatsAt.Valid || !n.row.Cpus.Valid || n.row.Cpus.Int64 <= 0 {
		return usage{}, usage{}, false
	}

	samples := make([]loadSample, 0, len(n.recent))
	for _, s := range n.recent {
		if inWindow(s.At, n.row.StatsAt.Int64) {
			samples = append(samples, s)
		}
	}

	if len(samples) == 0 {
		samples = append(samples, loadSample{
			At: n.row.StatsAt.Int64, CPUPercent: n.row.CpuPercent.Float64, MemoryBytes: n.row.MemoryUsedBytes.Int64,
			WorkersCPUPercent: ptrFloat(n.row.WorkersCpuPercent), WorkersMemoryBytes: ptrInt(n.row.WorkersMemoryBytes),
		})
	}

	cores := float64(n.row.Cpus.Int64) * 1000 / 100
	for _, s := range samples {
		host = host.plus(usage{cpuMillis: s.CPUPercent * cores, memoryBytes: float64(s.MemoryBytes)})

		if s.WorkersCPUPercent != nil {
			workers.cpuMillis += *s.WorkersCPUPercent * cores
		}

		if s.WorkersMemoryBytes != nil {
			workers.memoryBytes += float64(*s.WorkersMemoryBytes)
		}
	}

	k := float64(len(samples))

	return usage{host.cpuMillis / k, host.memoryBytes / k}, usage{workers.cpuMillis / k, workers.memoryBytes / k}, true
}

// staleStats reports whether a node's last stats are NodeStatsExpire old or more.
func (p *placement) staleStats(n *nodeLoad) bool {
	return n.row.StatsAt.Valid && p.now-n.row.StatsAt.Int64 >= NodeStatsExpire.Milliseconds()
}

// busy reports whether a node takes no new worker of the request by its measured load: its stats are stale, or its
// load with the worker's estimate is over a threshold. A node that never measured, or never said its size, is
// placed by its requests alone, as Koordinator lets a node without a NodeMetric through (load_aware.go:190-197).
func (p *placement) busy(n *nodeLoad, r request) bool {
	if p.staleStats(n) {
		return true
	}

	host, workers, ok := n.measuredLoad()
	if !ok || !n.sized() {
		return false
	}

	others := usage{cpuMillis: max(host.cpuMillis-workers.cpuMillis, 0),
		memoryBytes: max(host.memoryBytes-workers.memoryBytes, 0)}
	est := estimate(r)
	used := others.plus(workers).plus(n.pending).plus(est)
	alloc := n.allocatable()

	// An idle node running no workers whose host load is under threshold must not deadlock a single
	// worker that fits its allocatable simply because that worker's own VPA estimate exceeds the
	// threshold (issue #2287, e.g. 3450m * 85% > 65% of a 4-CPU node), as long as projected total
	// usage (host + pending + estimate) still stays within 100% of allocatable.
	cpuBusy := over(used.cpuMillis, alloc.cpuMillis, LoadCPUThreshold)
	if cpuBusy && n.active == 0 && over(est.cpuMillis, alloc.cpuMillis, LoadCPUThreshold) {
		cpuBusy = over(host.cpuMillis, alloc.cpuMillis, LoadCPUThreshold) ||
			over(used.cpuMillis, alloc.cpuMillis, 100)
	}

	memBusy := over(used.memoryBytes, alloc.memoryBytes, LoadMemoryThreshold)
	if memBusy && n.active == 0 && over(est.memoryBytes, alloc.memoryBytes, LoadMemoryThreshold) {
		memBusy = over(host.memoryBytes, alloc.memoryBytes, LoadMemoryThreshold) ||
			over(used.memoryBytes, alloc.memoryBytes, 100)
	}

	return cpuBusy || memBusy
}

// over reports whether used is over threshold percent of total, rounded to a whole percent as Koordinator's
// filterNodeUsage does; a total of 0 is skipped, as there (load_aware.go:316-330).
func over(used float64, total int64, threshold float64) bool {
	if total <= 0 {
		return false
	}

	return math.Round(used/float64(total)*100) > threshold
}

// pend counts a worker made at a time on the node at its estimate, while the node's stats are older than a whole
// StatsWindow after it, or the node has none.
func (n *nodeLoad) pend(createdAt int64, r request) {
	if !n.row.StatsAt.Valid || inWindow(createdAt, n.row.StatsAt.Int64) {
		n.pending = n.pending.plus(estimate(r))
	}
}

// othersOut is what the node's latest stats say its other processes use; nil for what its workers' use was not said.
func othersOut(row store.Node) (cpu *float64, memory *int64) {
	if row.WorkersCpuPercent.Valid {
		v := max(row.CpuPercent.Float64-row.WorkersCpuPercent.Float64, 0)
		cpu = &v
	}

	if row.WorkersMemoryBytes.Valid {
		v := max(row.MemoryUsedBytes.Int64-row.WorkersMemoryBytes.Int64, 0)
		memory = &v
	}

	return cpu, memory
}

func nullFloat(f *float64) sql.NullFloat64 {
	if f == nil {
		return sql.NullFloat64{}
	}

	return sql.NullFloat64{Float64: *f, Valid: true}
}

func ptrFloat(f sql.NullFloat64) *float64 {
	if !f.Valid {
		return nil
	}

	return &f.Float64
}

func ptrInt(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}

	return &n.Int64
}
