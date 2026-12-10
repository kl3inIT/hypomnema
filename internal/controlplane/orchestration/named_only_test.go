package orchestration

import (
	"path"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// The scenarios of a Node that takes only work that names it (issue #2297, part 1 of #2266): the owner's computer
// joins as a named-only Node; work that names no Node never goes there, even when it is the freest, and work that
// names it runs only there, waiting while it is offline.

// namedOnlyWorld is a world with a server Node, node_a, busier than the owner's laptop, which is named-only.
func namedOnlyWorld(t *testing.T) (w *world, server, laptop Node) {
	t.Helper()

	w = newSchedWorld(t)
	server = w.node
	laptop = w.addNode("laptop", 4, "claude")
	w.namedOnly(laptop, true)
	w.measureBoth(server, laptop)

	return w, server, laptop
}

// measureBoth has the server busy and the laptop idle, both connected now.
func (w *world) measureBoth(server, laptop Node) {
	w.measure(server, 16*gib, 50, 8*gib)
	w.measure(laptop, 16*gib, 5, 2*gib)
}

func (w *world) namedOnly(n Node, on bool) {
	w.t.Helper()

	got, err := w.s.UpdateNode(w.t.Context(), n.ID, NodeChange{NamedOnly: &on})
	require.NoError(w.t, err)
	require.Equal(w.t, on, got.NamedOnly)
}

// Acceptance 4: a Node is not named-only until the owner says so, and the freest Node takes work as before.
func TestANewNodeTakesAnyWork(t *testing.T) {
	t.Parallel()

	w := newSchedWorld(t)
	server := w.node
	laptop := w.addNode("laptop", 4, "claude")
	assert.False(t, laptop.NamedOnly)
	w.measureBoth(server, laptop)

	task := w.tasks(specs(1)...)[0]
	assert.Equal(t, map[string]string{task.Spec: laptop.ID}, w.placed(w.schedule().Created))
	assert.Empty(t, w.task(task.ID).NodeID)
}

// Acceptance 1: work that names no Node starts on the server even when the named-only Node is the freest, and
// waits rather than go there when the server cannot take it.
func TestWorkThatNamesNoNodeNeverGoesToANamedOnlyNode(t *testing.T) {
	t.Parallel()

	w, server, laptop := namedOnlyWorld(t)
	first := w.tasks(specs(1)...)[0]
	assert.Equal(t, map[string]string{first.Spec: server.ID}, w.placed(w.schedule().Created))

	require.NoError(t, w.s.DrainNode(t.Context(), server.ID, ByServer("")))
	second := w.tasks(NewTask{Ref: "b", Profile: "implementer", Spec: "b"})[0]
	w.measureBoth(server, laptop)
	require.Empty(t, w.schedule().Created)
	assert.Equal(t, ReasonNoNode, w.task(second.ID).WaitingReason)

	// Turned off, the laptop takes work again.
	w.namedOnly(laptop, false)
	assert.Equal(t, map[string]string{second.Spec: laptop.ID}, w.placed(w.schedule().Created))
}

// Acceptance 2: a Task that names the Node, by its name or its id, runs there, also when another Node is freer; while
// the Node is offline it waits and says why, and goes nowhere else.
func TestWorkThatNamesANodeRunsOnlyThere(t *testing.T) {
	t.Parallel()

	w, server, laptop := namedOnlyWorld(t)
	w.measure(server, 16*gib, 1, 1*gib)
	w.measure(laptop, 16*gib, 50, 12*gib)
	byName := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a", Node: "laptop"})[0]
	assert.Equal(t, laptop.ID, byName.NodeID)
	assert.Equal(t, map[string]string{byName.Spec: laptop.ID}, w.placed(w.schedule().Created))

	// The laptop goes offline: a Task that names it by id waits for it; the server stays connected and free.
	w.advance(NodeOfflineAfter)
	w.measure(server, 16*gib, 1, 1*gib)
	byID := w.tasks(NewTask{Ref: "b", Profile: "implementer", Spec: "b", Node: laptop.ID})[0]
	require.Empty(t, w.schedule().Created)
	assert.Equal(t, ReasonNamedNodeOffline+"laptop", w.task(byID.ID).WaitingReason)

	// It comes back, and the Task runs there.
	w.measureBoth(server, laptop)
	assert.Equal(t, map[string]string{byID.Spec: laptop.ID}, w.placed(w.schedule().Created))
}

// A Task may name a Node that is not named-only: it runs there and nowhere else.
func TestWorkThatNamesAnOrdinaryNodeRunsOnlyThere(t *testing.T) {
	t.Parallel()

	w, server, laptop := namedOnlyWorld(t)
	w.namedOnly(laptop, false)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a", Node: server.Name})[0]
	assert.Equal(t, map[string]string{task.Spec: server.ID}, w.placed(w.schedule().Created))
}

// A Task naming a Node that does not exist, or was removed, is refused when it is created.
func TestATaskNamingAnUnknownNodeIsRefused(t *testing.T) {
	t.Parallel()

	w, _, laptop := namedOnlyWorld(t)
	_, err := w.s.CreateTasks(t.Context(), w.run.ID, []NewTask{{Ref: "a", Profile: "implementer", Spec: "a",
		Node: "no-such-node"}})
	require.ErrorIs(t, err, ErrInvalid)

	require.NoError(t, w.s.RemoveNode(t.Context(), laptop.ID, ByServer("")))
	_, err = w.s.CreateTasks(t.Context(), w.run.ID, []NewTask{{Ref: "a", Profile: "implementer", Spec: "a",
		Node: laptop.ID}})
	require.ErrorIs(t, err, ErrInvalid)
}

// Acceptance 3, retries: a failed attempt of a Task that names no Node is not retried on the named-only Node, and
// one of a Task that names it is not retried elsewhere.
func TestARetryKeepsToItsNodes(t *testing.T) {
	t.Parallel()

	w, server, laptop := namedOnlyWorld(t)
	untargeted := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]
	named := w.tasks(NewTask{Ref: "b", Profile: "implementer", Spec: "b", Node: "laptop"})[0]
	created := w.schedule().Created
	require.Equal(t, map[string]string{untargeted.Spec: server.ID, named.Spec: laptop.ID}, w.placed(created))

	for _, id := range created {
		require.NoError(t, w.finish(w.begin(id), Outcome{Class: FailureWorkerError,
			Result: Result{Summary: "tests failed"}}))
	}

	// The server is drained and the laptop is offline: neither Task has anywhere to go.
	require.NoError(t, w.s.DrainNode(t.Context(), server.ID, ByServer("")))
	w.advance(BackoffMax + NodeOfflineAfter)
	w.measure(server, 16*gib, 1, 1*gib)
	require.Empty(t, w.schedule().Created)
	assert.Equal(t, ReasonNoNode, w.task(untargeted.ID).WaitingReason)
	assert.Equal(t, ReasonNamedNodeOffline+"laptop", w.task(named.ID).WaitingReason)
}

// Acceptance 3, recovery after a Node is lost: the named Task's worker on the laptop is lost with it, and the Task
// waits for the laptop rather than move to the server; the untargeted Task's server is lost and it does not move to
// the laptop.
func TestRecoveryAfterANodeLossKeepsToItsNodes(t *testing.T) {
	t.Parallel()

	w, server, laptop := namedOnlyWorld(t)
	untargeted := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]
	named := w.tasks(NewTask{Ref: "b", Profile: "implementer", Spec: "b", Node: "laptop"})[0]
	created := w.schedule().Created
	require.Equal(t, map[string]string{untargeted.Spec: server.ID, named.Spec: laptop.ID}, w.placed(created))
	for _, id := range created {
		w.begin(id)
	}

	// Both Nodes go silent, every lease runs out and the workers' outcomes stay unknown until they are taken as lost;
	// the server comes back drained, the laptop does not come back.
	w.advance(LeaseDuration + NodeOfflineAfter)
	require.Len(t, w.reap().Unknown, 2)
	w.advance(UnknownTimeout)
	require.Len(t, w.reap().Lost, 2)
	require.NoError(t, w.s.DrainNode(t.Context(), server.ID, ByServer("")))
	w.advance(BackoffMax)
	w.measure(server, 16*gib, 1, 1*gib)
	require.Empty(t, w.schedule().Created)
	assert.Equal(t, ReasonNamedNodeOffline+"laptop", w.task(named.ID).WaitingReason)

	// The server is drained, and the laptop back: the untargeted Task still does not go there.
	w.measure(laptop, 16*gib, 1, 1*gib)
	require.Equal(t, map[string]string{named.Spec: laptop.ID}, w.placed(w.schedule().Created))
	assert.Equal(t, ReasonNoNode, w.task(untargeted.ID).WaitingReason)
}

// Acceptance 3, hand-offs: a worker_error moves a Task to the next entry of its chain (issue #1997); the new entry's
// Conversation is placed by the same rule, so an untargeted Task does not land on the named-only Node, nor a named
// Task off its Node.
func TestAHandOffDownTheChainKeepsToItsNodes(t *testing.T) {
	t.Parallel()

	for _, scenario := range []struct {
		name  string
		names bool
	}{
		{name: "untargeted"},
		{name: "named", names: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()

			w := fiveEntryWorld(t)
			server := w.node
			laptop := w.addNode("laptop", 12, "claude", "codex", "omp")
			w.namedOnly(laptop, true)
			home, away := server, laptop
			nt := NewTask{Ref: "chain", Spec: "work"}
			if scenario.names {
				home, away = laptop, server
				nt.Node = laptop.Name
			}
			task := w.tasks(nt)[0]

			created := w.schedule().Created
			require.Len(t, created, 1)
			first := w.dispatchOf(created[0])
			require.Equal(t, home.ID, first.NodeID)
			require.NoError(t, w.finish(w.begin(first.ID), Outcome{Class: FailureWorkerError,
				Result: Result{Summary: "stopped without finish"}}))

			// Its own Node goes away; the other is connected and free.
			require.NoError(t, w.s.DrainNode(t.Context(), home.ID, ByServer("")))
			w.alive(away)
			w.alive(home)
			assert.Empty(t, w.schedule().Created)
			assert.Equal(t, TaskReady, w.task(task.ID).Status)

			require.NoError(t, w.s.ResumeNode(t.Context(), home.ID, ByServer("")))
			w.alive(away)
			w.alive(home)
			created = w.schedule().Created
			require.Len(t, created, 1)
			second := w.dispatchOf(created[0])
			assert.NotEqual(t, first.Model, second.Model)
			assert.Equal(t, home.ID, second.NodeID)
		})
	}
}

// A named Task whose worker failed on its Node goes down its chain there; while the Node is offline it says so, not
// that its accounts cool.
func TestAHandOffOfANamedTaskWaitsForItsOfflineNode(t *testing.T) {
	t.Parallel()

	w := fiveEntryWorld(t)
	server := w.node
	laptop := w.addNode("laptop", 12, "claude", "codex", "omp")
	task := w.tasks(NewTask{Ref: "chain", Spec: "work", Node: laptop.Name})[0]
	first := failWorkerError(t, w)
	require.Equal(t, laptop.ID, first.NodeID)

	w.advance(NodeOfflineAfter)
	w.alive(server)
	require.Empty(t, w.schedule().Created)
	assert.Equal(t, ReasonNamedNodeOffline+"laptop", w.task(task.ID).WaitingReason)
}

// A Node made named-only while an untargeted Task's worker runs there takes no new Conversation of that Task: its
// hand-off down the chain starts on the server.
func TestAHandOffOfAnUntargetedTaskLeavesANodeMadeNamedOnly(t *testing.T) {
	t.Parallel()

	w := fiveEntryWorld(t)
	server := w.node
	laptop := w.addNode("laptop", 12, "claude", "codex", "omp")
	measureRoles := func() {
		for _, n := range []struct {
			id   string
			cpu  float64
			used int64
		}{{server.ID, 50, 8 * gib}, {laptop.ID, 5, 2 * gib}} {
			require.NoError(t, w.s.NodeHello(t.Context(), n.id, Hello{
				WorktreeRoot: "/srv/wt", System: SystemInfo{CPUs: 8, MemoryBytes: 16 * gib},
				Runtimes: []RuntimeInfo{{Runtime: "claude", Path: "/bin/claude", Version: "1.0.0"},
					{Runtime: "codex", Path: "/bin/codex", Version: "1.0.0"},
					{Runtime: "omp", Path: "/bin/omp", Version: "1.0.0"}},
			}))
			require.NoError(t, w.s.NodeStats(t.Context(), n.id, SystemStats{CPUPercent: n.cpu, MemoryUsedBytes: n.used}))
		}
	}
	measureRoles()
	w.tasks(NewTask{Ref: "chain", Spec: "work"})
	created := w.schedule().Created
	require.Len(t, created, 1)
	first := w.dispatchOf(created[0])
	require.Equal(t, laptop.ID, first.NodeID)

	w.namedOnly(laptop, true)
	require.NoError(t, w.finish(w.begin(first.ID), Outcome{Class: FailureWorkerError,
		Result: Result{Summary: "stopped without finish"}}))
	measureRoles()
	created = w.schedule().Created
	require.Len(t, created, 1)
	second := w.dispatchOf(created[0])
	assert.NotEqual(t, first.Model, second.Model)
	assert.Equal(t, server.ID, second.NodeID)
	assert.False(t, second.Handoff)
}

// A Conversation whose session could not be resumed is replaced by a new one (issue #688); on a Node made named-only
// meanwhile, the new one of an untargeted Task starts elsewhere.
func TestAFailedResumeOfAnUntargetedTaskLeavesANodeMadeNamedOnly(t *testing.T) {
	t.Parallel()

	w := newSchedWorld(t)
	server := w.node
	laptop := w.addNode("laptop", 4, "claude")
	w.measureBoth(server, laptop)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	first := w.dispatchOf(created[0])
	require.Equal(t, laptop.ID, first.NodeID)
	require.NoError(t, w.finish(w.begin(first.ID), success("done")))

	_, err := w.s.FollowUpTask(t.Context(), task.ID, AddressCoordinator, "one more thing")
	require.NoError(t, err)
	w.measureBoth(server, laptop)
	created = w.schedule().Created
	require.Len(t, created, 1)
	second := w.dispatchOf(created[0])
	require.Equal(t, first.ConversationID, second.ConversationID)

	w.namedOnly(laptop, true)
	require.NoError(t, w.finish(w.begin(second.ID), Outcome{Class: FailureWorkerError, ResumeFailed: true,
		Result: Result{Summary: "session not found", Exit: Exit{Kind: "exit"}}}))
	w.measureBoth(server, laptop)
	created = w.schedule().Created
	require.Len(t, created, 1)
	third := w.dispatchOf(created[0])
	assert.NotEqual(t, first.ConversationID, third.ConversationID)
	assert.Equal(t, server.ID, third.NodeID)
	assert.False(t, third.Handoff)
}

// A Dispatch asked for directly keeps to the rule too: a new Conversation of an untargeted Task is refused on a
// named-only Node.
func TestADirectDispatchOfAnUntargetedTaskIsRefusedOnANamedOnlyNode(t *testing.T) {
	t.Parallel()

	w, _, laptop := namedOnlyWorld(t)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]
	_, err := w.s.CreateDispatch(t.Context(), task.ID, DispatchSpec{NodeID: laptop.ID,
		Worktree: path.Join("/srv/wt", task.RunID, task.ID), Runtime: "claude", AccountRef: profilestore.GatewayAccountRef})
	require.ErrorIs(t, err, ErrInvalid)
}

// A Task naming an offline Node says it waits for that Node, also when every Antigravity account is busy with other
// work (issue #2067's wait does not hide it).
func TestANamedNodeOfflineIsNotHiddenByBusyAgyAccounts(t *testing.T) {
	t.Parallel()

	w, _, nodes := newAgyChainWorld(t, 1, "server_agy", "laptop_agy")
	w.advance(NodeOfflineAfter)
	w.aliveAll(nodes[0])
	made := make([]NewTask, agyWorkersPerAccount)
	for i := range made {
		made[i] = NewTask{Ref: string(rune('a' + i)), Kind: "narrow", Spec: "work"}
	}
	w.tasks(made...)
	named := w.tasks(NewTask{Ref: "named", Kind: "narrow", Spec: "work", Node: "laptop_agy"})[0]

	require.Len(t, w.schedule().Created, agyWorkersPerAccount)
	w.aliveAll(nodes[0])
	require.Empty(t, w.schedule().Created)
	assert.Equal(t, ReasonNamedNodeOffline+"laptop_agy", w.task(named.ID).WaitingReason)
}

// Regression (issue #2357, P2): when an untargeted Task starts on a node later made named-only and hits a usage
// limit, placeRoleBackup must not stop on a per-entry wait reason (e.g. no_node for a backup runtime missing from the
// remaining nodes) and must continue to a later chain entry that can run on another node, with Handoff cleared.
func TestRoleBackupContinuesPastPerEntryWaitWhenLeavingNamedOnlyNode(t *testing.T) {
	t.Parallel()

	w := fiveEntryWorld(t)
	server := w.node
	laptop := w.addNode("laptop", 12, "claude", "codex", "omp")
	measure := func() {
		require.NoError(t, w.s.NodeHello(t.Context(), server.ID, Hello{
			WorktreeRoot: "/srv/wt", System: SystemInfo{CPUs: 8, MemoryBytes: 16 * gib},
			Runtimes: []RuntimeInfo{{Runtime: "omp", Path: "/bin/omp", Version: "1.0.0"}},
		}))
		require.NoError(t, w.s.NodeStats(t.Context(), server.ID, SystemStats{CPUPercent: 50, MemoryUsedBytes: 8 * gib}))
		require.NoError(t, w.s.NodeHello(t.Context(), laptop.ID, Hello{
			WorktreeRoot: "/srv/wt", System: SystemInfo{CPUs: 8, MemoryBytes: 16 * gib},
			Runtimes: []RuntimeInfo{
				{Runtime: "claude", Path: "/bin/claude", Version: "1.0.0"},
				{Runtime: "codex", Path: "/bin/codex", Version: "1.0.0"},
				{Runtime: "omp", Path: "/bin/omp", Version: "1.0.0"},
			},
		}))
		require.NoError(t, w.s.NodeStats(t.Context(), laptop.ID, SystemStats{CPUPercent: 5, MemoryUsedBytes: 2 * gib}))
	}
	measure()

	w.tasks(NewTask{Ref: "chain", Spec: "work"})
	created := w.schedule().Created
	require.Len(t, created, 1)
	first := w.dispatchOf(created[0])
	require.Equal(t, laptop.ID, first.NodeID)
	require.Equal(t, "codex-subscription/gpt-6.2-sol", first.Model)

	w.namedOnly(laptop, true)
	end := w.clock.Now().Add(10 * time.Minute)
	require.NoError(t, w.finish(w.begin(first.ID), Outcome{
		Class:    FailureRateLimited,
		ResetsAt: &end,
		Result:   Result{Summary: "rate limited"},
	}))
	measure()

	// Entry 2 (claude) has no eligible node because server only serves omp and laptop is now named-only;
	// placeRoleBackup must skip past that per-entry no_node wait and land entry 3 (omp) on server.
	created = w.schedule().Created
	require.Len(t, created, 1)
	second := w.dispatchOf(created[0])
	assert.Equal(t, server.ID, second.NodeID)
	assert.Equal(t, "opencode-go/deepseek-v4.1-flash", second.Model)
	assert.False(t, second.Handoff)
}

// Regression (issue #2357, P3): profile availability ignores named-only nodes for untargeted work, while a Task
// naming a named-only node with low disk still sees nodes_low_disk rather than no_node.
func TestAvailabilityRespectsNamedOnly(t *testing.T) {
	t.Parallel()

	w, server, laptop := namedOnlyWorld(t)
	require.NoError(t, w.s.DrainNode(t.Context(), server.ID, ByServer("")))
	w.measureBoth(server, laptop)

	profiles, err := w.s.Profiles().ListProfiles(t.Context())
	require.NoError(t, err)
	var impl *profilestore.Profile
	for i := range profiles {
		if profiles[i].Name == "implementer" {
			impl = &profiles[i]
			break
		}
	}
	require.NotNil(t, impl)
	require.NotNil(t, impl.Availability)
	assert.False(t, impl.Availability.Available)
	assert.Equal(t, ReasonNoNode, impl.Availability.Reason)

	// A named Task targeting the named-only laptop with low disk still reports nodes_low_disk.
	require.NoError(t, w.s.NodeDisk(t.Context(), laptop.ID, w.diskSample(0)))
	named := w.tasks(NewTask{Ref: "named", Profile: "implementer", Spec: "work", Node: laptop.Name})[0]
	require.Empty(t, w.schedule().Created)
	assert.Equal(t, ReasonNodesLowDisk, w.task(named.ID).WaitingReason)
}

// Regression (issue #2357, P3): whitespace-only node input is rejected, and naming a node by its exact id resolves
// even when another live node's name equals that id.
func TestNamedNodeRejectsBlankAndPrefersExactID(t *testing.T) {
	t.Parallel()

	w, _, laptop := namedOnlyWorld(t)
	_, err := w.s.CreateTasks(t.Context(), w.run.ID, []NewTask{{
		Ref: "blank", Profile: "implementer", Spec: "work", Node: "   ",
	}})
	require.ErrorIs(t, err, ErrInvalid)

	// Another live node whose name collides with laptop's ID must not make laptop.ID ambiguous.
	w.addNode(laptop.ID, 4, "claude")
	task := w.tasks(NewTask{Ref: "exact-id", Profile: "implementer", Spec: "work", Node: laptop.ID})[0]
	assert.Equal(t, laptop.ID, task.NodeID)
}
