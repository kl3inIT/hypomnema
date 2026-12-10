package orchestration

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// The scenarios of placing by measured load (issue #2287 part 5), as Koordinator's LoadAware filter does: a node
// takes a new worker only while what it measures, plus what was placed on it since, plus the new worker's estimate
// stay under 65% of its allocatable CPU and 95% of its memory; a node whose stats are older than 180 s takes none.

// loadNode is a node with 8 CPUs and 16 GiB that said its size, and nothing measured yet: its allocatable is 8000
// millicores and 15 GiB, so the CPU threshold is 5200 millicores. A default worker asks 1000 millicores and 3 GiB,
// estimated at 850 and 2.1 GiB.
func (w *world) loadNode(name string) Node {
	w.t.Helper()

	n := w.addNode(name, 4, "claude")
	require.NoError(w.t, w.s.NodeHello(w.t.Context(), n.ID, Hello{
		WorktreeRoot: "/srv/wt", System: SystemInfo{CPUs: 8, MemoryBytes: 16 * gib},
		Runtimes: []RuntimeInfo{{Runtime: "claude", Path: "/usr/local/bin/claude", Version: "1.0.0"}},
	}))

	return n
}

// stats is one heartbeat's measurement of the node, now.
func (w *world) stats(n Node, st SystemStats) {
	w.t.Helper()

	w.alive(n)
	require.NoError(w.t, w.s.NodeStats(w.t.Context(), n.ID, st))
}

// heartbeats are heartbeats HeartbeatEvery apart, the first now, each with the CPU in use by the node's processes
// Hypomnema did not place (none of its workers run) and 4 GiB of memory used.
func (w *world) heartbeats(n Node, cpu ...float64) {
	w.t.Helper()

	for i, c := range cpu {
		if i > 0 {
			w.advance(nodeproto.HeartbeatEvery)
		}

		w.stats(n, SystemStats{CPUPercent: c, MemoryUsedBytes: 4 * gib})
	}
}

// Scenario: a node at 70% CPU from processes Hypomnema did not place (a CI runner, ollama) takes no new worker, and
// the Task waits with nodes_busy, which resolves by itself and is not escalated.
func TestPlacementRefusesANodeBusyWithOthersWork(t *testing.T) {
	t.Parallel()

	w := newScoreWorld(t)
	busy := w.loadNode("node_busy")
	w.heartbeats(busy, 70, 70, 70)

	task := w.tasks(specs(1)...)[0]
	out := w.schedule()
	assert.Empty(t, out.Created, "70% measured + 850 millicores is over 65% of 8000")
	assert.Equal(t, ReasonNodesBusy, w.task(task.ID).WaitingReason)

	w.advance(UnplaceableAfter)
	w.heartbeats(busy, 70)
	assert.Empty(t, w.schedule().Escalations, "a busy node frees by itself")
}

// Scenario: the same node at 20% takes the worker.
func TestPlacementTakesANodeLightlyLoadedByOthers(t *testing.T) {
	t.Parallel()

	w := newScoreWorld(t)
	light := w.loadNode("node_light")
	w.heartbeats(light, 20, 20, 20)

	w.tasks(specs(1)...)
	assert.Equal(t, map[string]string{"a": light.ID}, w.placed(w.schedule().Created))
}

// Scenario: a worker placed 10 s ago counts at its estimate until a measurement taken a whole StatsWindow after it
// was placed, as Koordinator counts a pod at its estimate until a metric newer than its placement by the report
// interval (pod_assign_cache.go:638-642). At 50% (4000 millicores) the first worker fits (4850); the second does
// not while the first is still estimated (5700); once the node has measured for a window with the first running,
// the second fits on what was measured.
func TestPlacementCountsAJustPlacedWorkerAtItsEstimate(t *testing.T) {
	t.Parallel()

	w := newScoreWorld(t)
	w.building()
	n := w.loadNode("node_n")
	w.heartbeats(n, 50)

	w.tasks(specs(1)...)
	require.Equal(t, map[string]string{"a": n.ID}, w.placed(w.schedule().Created))

	w.advance(10 * time.Second)
	w.heartbeats(n, 50)
	b := w.tasks(NewTask{Ref: "b", Profile: "implementer", Spec: "b"})[0]
	assert.Empty(t, w.schedule().Created, "a, placed 10 s ago, still counts at 850 millicores")
	assert.Equal(t, ReasonNodesBusy, w.task(b.ID).WaitingReason)

	w.heartbeats(n, 50, 50, 50, 50, 50, 50)
	assert.Equal(t, map[string]string{"b": n.ID}, w.placed(w.schedule().Created),
		"the node has measured a for a whole window: it counts at what was measured")
}

// Scenario: a node whose last stats are older than 180 s takes no new work, though it is still connected; at 179 s
// it still does. A node that never measured is placed by its requests alone, as Koordinator skips a node without
// a NodeMetric (load_aware.go:190-197).
func TestPlacementRefusesANodeWithStaleStats(t *testing.T) {
	t.Parallel()

	w := newScoreWorld(t)
	n := w.loadNode("node_n")
	w.heartbeats(n, 10)

	w.advance(NodeStatsExpire - time.Second)
	w.alive(n)
	w.tasks(specs(1)...)
	require.Equal(t, map[string]string{"a": n.ID}, w.placed(w.schedule().Created), "179 s old")

	w.advance(time.Second)
	w.alive(n)
	b := w.tasks(NewTask{Ref: "b", Profile: "implementer", Spec: "b"})[0]
	assert.Empty(t, w.schedule().Created, "180 s old")
	assert.Equal(t, ReasonNodesBusy, w.task(b.ID).WaitingReason)

	never := w.loadNode("node_never")
	assert.Equal(t, map[string]string{"b": never.ID}, w.placed(w.schedule().Created))
}

// Scenario: one spike does not decide: the node's load is the average of its heartbeats of the last StatsWindow, as
// Trimaran reads a node's Average and koordlet reports the average over its window
// (states_nodemetric.go:339-352). Two heartbeats at 20% and one at 95% average 45%: it takes the worker. Heartbeats
// a whole window old are left out: one at 60% a window later refuses the next, though with the old three it would
// average 49%.
func TestPlacementAveragesTheLastHeartbeats(t *testing.T) {
	t.Parallel()

	w := newScoreWorld(t)
	w.building()
	n := w.loadNode("node_n")
	w.heartbeats(n, 20, 20, 95)

	w.tasks(specs(1)...)
	require.Equal(t, map[string]string{"a": n.ID}, w.placed(w.schedule().Created))

	w.advance(StatsWindow)
	w.heartbeats(n, 60)
	w.tasks(NewTask{Ref: "b", Profile: "implementer", Spec: "b"})
	assert.Empty(t, w.schedule().Created, "60% + 850 millicores is over 5200")
}

// Scenario: Hypomnema's own workers measured by the node (its workers' slice) are told apart from the rest: the
// node shows what its other processes use, host use less its workers', never below 0. A node that does not measure
// its workers shows nothing for them.
func TestANodeShowsWhatOthersUse(t *testing.T) {
	t.Parallel()

	w := newScoreWorld(t)
	n := w.loadNode("node_n")
	cpu, mem := 30.0, 6*gib
	w.stats(n, SystemStats{CPUPercent: 50, MemoryUsedBytes: 10 * gib, WorkersCPUPercent: &cpu, WorkersMemoryBytes: &mem})

	got, err := w.s.GetNode(t.Context(), n.ID)
	require.NoError(t, err)
	require.NotNil(t, got.Stats)
	require.NotNil(t, got.Stats.OthersCPUPercent)
	require.NotNil(t, got.Stats.OthersMemoryBytes)
	assert.InDelta(t, 20.0, *got.Stats.OthersCPUPercent, 1e-9)
	assert.Equal(t, 4*gib, *got.Stats.OthersMemoryBytes)

	over := 12 * gib
	w.stats(n, SystemStats{CPUPercent: 50, MemoryUsedBytes: 10 * gib, WorkersCPUPercent: &cpu, WorkersMemoryBytes: &over})
	got, err = w.s.GetNode(t.Context(), n.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(0), *got.Stats.OthersMemoryBytes,
		"skew between host and slice reads cannot make others negative")

	plain := w.loadNode("node_plain")
	w.stats(plain, SystemStats{CPUPercent: 50, MemoryUsedBytes: 10 * gib})
	got, err = w.s.GetNode(t.Context(), plain.ID)
	require.NoError(t, err)
	assert.Nil(t, got.Stats.OthersCPUPercent)
	assert.Nil(t, got.Stats.OthersMemoryBytes)
}
