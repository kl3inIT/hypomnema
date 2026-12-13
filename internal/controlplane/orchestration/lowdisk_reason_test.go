package orchestration

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// issue2701Node is a node of issue #2701's table, measured live on 2026-12-13: its size, what its running Dispatches
// request, and its free disk against the 5 GiB floor.
type issue2701Node struct {
	name      string
	cpus      int
	memory    int64
	cpuMillis int64
	memoryMiB int64
	free      int64
}

// issue2701Table rebuilds the issue's six nodes with their running requests and disk samples, and returns them by
// name.
func issue2701Table(w *world, rows []issue2701Node) map[string]Node {
	w.t.Helper()
	ctx := w.t.Context()

	nodes := map[string]Node{}
	for _, row := range rows {
		n, _, err := w.s.AddNode(ctx, row.name, 0)
		require.NoError(w.t, err)
		require.NoError(w.t, w.s.NodeHello(ctx, n.ID, Hello{
			WorktreeRoot: "/srv/wt", DiskPolicy: true, System: SystemInfo{CPUs: row.cpus, MemoryBytes: row.memory},
			Runtimes: []RuntimeInfo{{Runtime: "claude", Path: "/usr/local/bin/claude", Version: "1.0.0"}},
		}))
		require.NoError(w.t, w.s.NodeDisk(ctx, n.ID, w.diskSample(100<<30)))
		nodes[row.name] = n

		if row.memoryMiB == 0 {
			continue
		}

		profile := "fill-" + strings.ToLower(row.name)
		_, _, err = w.s.Profiles().ApplyProfile(ctx, "", fmt.Sprintf("name: %s\ndescription: d\nruntime: claude\n"+
			"model: {provider: model-gateway}\nrequests: {cpu: %dm, memory: %dMi}\n", profile, row.cpuMillis, row.memoryMiB))
		require.NoError(w.t, err)
		w.tasks(NewTask{Ref: profile, Profile: profile, Spec: profile, Node: n.ID})
		created := w.schedule().Created
		require.Len(w.t, created, 1, "the running work of %s", row.name)
		require.Equal(w.t, n.ID, w.dispatchOf(created[0]).NodeID)
	}

	// E was last heard from about 29 hours before the table was read: it is not connected.
	w.advance(NodeOfflineAfter)
	for _, row := range rows {
		if row.name == "E" {
			continue
		}
		w.alive(nodes[row.name])
		require.NoError(w.t, w.s.NodeDisk(ctx, nodes[row.name].ID, w.diskSample(row.free)))
	}

	return nodes
}

// Scenario: issue #2701's table, with what the live nodes said beside it on 2026-12-13: E (24 CPUs, 31.4 GiB, idle)
// was not connected, and F, below its disk floor, measured 78% CPU and 40.7 GB of its memory in use. A review of
// 10.92 GiB and 5.84 CPUs fits no node: A and B are full by requests, C and D too small for it, E gone, and F busy by
// its measured load as well as low on disk. The reviews wait for room on A and B, nodes_full, not for F's disk,
// which would not take them when freed; once F's load falls, its disk alone keeps them out and they say so.
func TestReviewsWaitForRoomWhenTheLowDiskNodeIsBusyToo(t *testing.T) {
	t.Parallel()

	w := newScoreWorld(t)
	ctx := t.Context()
	rows := []issue2701Node{
		{name: "A", cpus: 12, memory: 313 * gib / 10, cpuMillis: 11100, memoryMiB: 26726, free: 106 << 30},
		{name: "B", cpus: 8, memory: 156 * gib / 10, cpuMillis: 7100, memoryMiB: 14029, free: 69 << 30},
		{name: "C", cpus: 12, memory: 72 * gib / 10, cpuMillis: 2200, memoryMiB: 5325, free: 202 << 30},
		{name: "D", cpus: 4, memory: 156 * gib / 10, free: 32 << 30},
		{name: "E", cpus: 24, memory: 314 * gib / 10, free: 21 << 30},
		{name: "F", cpus: 15, memory: 47 * gib, cpuMillis: 6700, memoryMiB: 16077, free: 2 << 30},
	}
	nodes := issue2701Table(w, rows)
	w.stats(nodes["F"], SystemStats{CPUPercent: 78, MemoryUsedBytes: 40710410240})

	_, _, err := w.s.Profiles().ApplyProfile(ctx, "", "name: big-reviewer\ndescription: d\nruntime: claude\n"+
		"model: {provider: model-gateway}\nrequests: {cpu: 5840m, memory: 11182Mi}\n")
	require.NoError(t, err)

	reviews := w.tasks(
		NewTask{Ref: "r1", Profile: "big-reviewer", Spec: "review 1"},
		NewTask{Ref: "r2", Profile: "big-reviewer", Spec: "review 2"},
		NewTask{Ref: "r3", Profile: "big-reviewer", Spec: "review 3"},
		NewTask{Ref: "r4", Profile: "big-reviewer", Spec: "review 4"},
	)
	assert.Empty(t, w.schedule().Created)
	for _, review := range reviews {
		assert.Equal(t, ReasonNodesFull, w.task(review.ID).WaitingReason, review.Spec)
	}

	// Placement averages a node's heartbeats over StatsWindow: F is quiet for a whole window.
	w.advance(StatsWindow + time.Second)
	for _, row := range rows[:4] {
		w.alive(nodes[row.name])
		require.NoError(t, w.s.NodeDisk(ctx, nodes[row.name].ID, w.diskSample(row.free)))
	}
	w.alive(nodes["F"])
	require.NoError(t, w.s.NodeDisk(ctx, nodes["F"].ID, w.diskSample(2<<30)))
	w.stats(nodes["F"], SystemStats{CPUPercent: 5, MemoryUsedBytes: 4 * gib})
	assert.Empty(t, w.schedule().Created)
	for _, review := range reviews {
		assert.Equal(t, ReasonNodesLowDisk, w.task(review.ID).WaitingReason, review.Spec)
	}
}

// Scenario (review of issue #2701's fix): one node, as the README's one-node setup has, busy by its measured load
// and below its disk floor at once. The Task waits for that node, with a reason it will leave: its disk, not
// no_node, which says no node could ever take it.
func TestATaskWaitsForTheOnlyNodeBusyAndLowOnDisk(t *testing.T) {
	t.Parallel()

	w := newScoreWorld(t)
	nodes := issue2701Table(w, []issue2701Node{{name: "F", cpus: 15, memory: 47 * gib, free: 2 << 30}})
	w.stats(nodes["F"], SystemStats{CPUPercent: 78, MemoryUsedBytes: 8 * gib})

	task := w.tasks(NewTask{Ref: "review", Spec: "review"})[0]
	assert.Empty(t, w.schedule().Created)
	assert.Equal(t, ReasonNodesLowDisk, w.task(task.ID).WaitingReason)
}
