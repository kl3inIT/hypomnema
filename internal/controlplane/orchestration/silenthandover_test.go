package orchestration

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// The scenarios of issue #2929, part 4: with silent_handover on, the work of a silent node is handed over after 17
// minutes. The same with the real daemon is in internal/e2e.

// reapStep is how far apart the reaper's passes are here; every limit under test is a multiple of it.
const reapStep = 15 * time.Second

// silentWorld is a world with the switch on, whose Tasks run on node_a and could run on node_b.
type silentWorld struct {
	*world
	other Node
	chat  string
}

func newSilentWorld(t *testing.T) *silentWorld {
	t.Helper()

	w := &silentWorld{world: newWorld(t)}
	w.other = w.addNode("node_b", 4, "claude")

	chat, err := w.s.CreateChat(t.Context(), "", "Ship it")
	require.NoError(t, err)
	w.chat = chat.ID
	w.run, err = w.s.CreateRun(t.Context(), NewRun{Objective: "Ship it", CreatedBy: "pi", ChatID: chat.ID})
	require.NoError(t, err)
	w.switchOn()

	return w
}

func (w *silentWorld) switchOn() { WithSilentHandover(true)(w.s) }

// restart is a new control-plane process on the same database.
func (w *silentWorld) restart() {
	w.s = New(w.db, w.clock, w.s.newID)
	w.s.random = func() float64 { return 0.5 }
	w.switchOn()
}

func (w *silentWorld) implement(ref string) Task {
	w.t.Helper()

	return w.tasks(NewTask{Ref: ref, Profile: "implementer", Spec: ref})[0]
}

// startOn runs a Dispatch of the Task on the node.
func (w *silentWorld) startOn(n Node, taskID string) (Dispatch, NodeCall) {
	w.t.Helper()
	w.alive(n)

	d, err := w.s.CreateDispatch(w.t.Context(), taskID, DispatchSpec{
		NodeID: n.ID, Worktree: "/srv/wt/a", Runtime: "claude", AccountRef: profilestore.GatewayAccountRef,
	})
	require.NoError(w.t, err)

	return d, w.begin(d.ID)
}

func (w *silentWorld) permit() {
	w.t.Helper()
	require.NoError(w.t, w.s.PermitReleases(w.t.Context()))
}

// arm has the node permitted to release the Dispatch, and state so in the beat after.
func (w *silentWorld) arm(c *NodeCall) {
	w.t.Helper()
	w.alive(w.other)
	w.permit()
	require.Equal(w.t, nodeproto.SilentReleasePermitted, w.heartbeat(*c).SilentRelease)
	c.ReleasePermitted = true
	w.heartbeat(*c)
}

// pass lets d go by with only the nodes given in contact, and returns what the reaper ended as lost.
func (w *silentWorld) pass(d time.Duration, inContact ...Node) []string {
	w.t.Helper()

	var lost []string

	for range d / reapStep {
		w.advance(reapStep)
		for _, n := range inContact {
			w.alive(n)
		}
		w.permit()
		lost = append(lost, w.reap().Lost...)
	}

	return lost
}

func (w *silentWorld) nodeSilences(taskID string) int {
	w.t.Helper()

	var n int
	require.NoError(w.t, w.db.QueryRowContext(w.t.Context(), "SELECT node_silences FROM tasks WHERE id = ?", taskID).
		Scan(&n))

	return n
}

// notices are the payloads of the escalations of the kind, whichever Task they are on.
func (w *silentWorld) notices(kind EscalationKind) []map[string]any {
	w.t.Helper()

	page, err := w.s.ListEvents(w.t.Context(), 0, EventFilter{}, 1000)
	require.NoError(w.t, err)

	var out []map[string]any
	for _, e := range page.Events {
		var p map[string]any
		require.NoError(w.t, json.Unmarshal([]byte(e.Payload), &p))
		if e.Kind == EventEscalation && p["kind"] == string(kind) {
			out = append(out, p)
		}
	}

	return out
}

func (w *silentWorld) wakes() []string {
	w.t.Helper()

	_, err := w.s.WakeChats(w.t.Context())
	require.NoError(w.t, err)
	msgs, err := w.s.ListChatMessages(w.t.Context(), w.chat, 0, 0)
	require.NoError(w.t, err)

	var out []string
	for _, m := range msgs {
		out = append(out, m.Text)
	}

	return out
}

// ask records a request of the worker for the owner to answer.
func (w *silentWorld) request(d Dispatch) Approval {
	w.t.Helper()

	a, granted, err := w.s.AskApproval(w.t.Context(), share(d.ID, "digest-"+d.ID))
	require.NoError(w.t, err)
	require.False(w.t, granted)

	return a
}

func (w *silentWorld) answer(a Approval, approve bool, scope ApprovalScope) {
	w.t.Helper()

	_, err := w.s.DecideApproval(w.t.Context(), a.ID, approve, scope)
	require.NoError(w.t, err)
}

// Scenario (acceptance 1): one node goes silent with a worker it may release, and another node could run its Task. At
// 17:00, not before, the Dispatch ends lost, the Task's count moves, one notice is written, and the Task's next
// Dispatch goes to the other node.
func TestASilentNodesWorkIsHandedOverAfter17Minutes(t *testing.T) {
	t.Parallel()

	w := newSilentWorld(t)
	task := w.implement("a")
	d, c := w.start(task.ID)
	w.arm(&c)
	silentSince := w.clock.now

	require.Empty(t, w.pass(SilentHandoverAfter-reapStep, w.other))
	assert.Equal(t, DispatchUnknown, w.dispatchOf(d.ID).Status)
	require.Equal(t, []string{d.ID}, w.pass(reapStep, w.other))

	got := w.dispatchOf(d.ID)
	assert.Equal(t, DispatchFailed, got.Status)
	assert.Equal(t, FailureLost, got.FailureClass)
	require.NotNil(t, got.Result)
	assert.Equal(t, summarySilentHandover, got.Result.Summary)
	assert.Equal(t, CloseInterrupted, w.conversation(d.ConversationID).CloseReason)
	assert.Equal(t, TaskReady, w.task(task.ID).Status)
	assert.Equal(t, 1, w.task(task.ID).FailureCount, "one counted failure, as at the hour")
	assert.Equal(t, 1, w.nodeSilences(task.ID))

	told := w.notices(EscalationSilentHandover)
	require.Len(t, told, 1)
	assert.Equal(t, "node_a", told[0]["node"])
	assert.Equal(t, silentSince.UTC().Format(time.RFC3339), told[0]["silent_since"])
	assert.Equal(t, []any{map[string]any{"task_id": task.ID}}, told[0]["handed_over"])
	assert.Empty(t, w.notices(EscalationSilentHold))

	w.pass(BackoffBase, w.other, w.node)
	created := w.schedule().Created
	require.Len(t, created, 1)
	next := w.dispatchOf(created[0])
	assert.Equal(t, w.other.ID, next.NodeID)
	assert.True(t, next.Recovery)
	assert.Len(t, w.notices(EscalationSilentHandover), 1)
}

// Scenario (row 14): of a node's three Tasks one is handed over. The notice says which, and why the others wait.
func TestTheHandoverNoticeSaysWhatIsLeftWaiting(t *testing.T) {
	t.Parallel()

	w := newSilentWorld(t)
	free, asked := w.implement("free"), w.implement("asked")
	named := w.tasks(NewTask{Ref: "named", Profile: "implementer", Spec: "named", Node: w.node.ID})[0]
	d, c := w.start(free.ID)
	da, _ := w.start(asked.ID)
	w.start(named.ID)
	w.request(da)
	w.arm(&c)

	require.Equal(t, []string{d.ID}, w.pass(SilentHandoverAfter, w.other))
	told := w.notices(EscalationSilentHandover)
	require.Len(t, told, 1)
	assert.Equal(t, []any{map[string]any{"task_id": free.ID}}, told[0]["handed_over"])
	assert.ElementsMatch(t, []any{
		map[string]any{"task_id": asked.ID, "why": stayRequest},
		map[string]any{"task_id": named.ID, "why": stayNamed},
	}, told[0]["waiting"])

	text := strings.Join(w.wakes(), "\n")
	assert.Contains(t, text, "node_a")
	assert.Contains(t, text, "not confirmed")
	assert.Contains(t, text, "waits for a place on another node: "+free.ID, "no replacement is placed yet")
	assert.Contains(t, text, stayRequest)
}

// Scenario (acceptance 2): after an early ending the old node is back before the back-off ends, the offer to the
// other node expires unstarted, that node leaves, and an hour passes. The Task never goes back to the old node: it
// waits, escalated as other waits are, and starts once another node can take it. From that start on the old node is
// a node like the others.
func TestAHandedOverTaskNeverReturnsToTheNodeItLeft(t *testing.T) {
	t.Parallel()

	w := newSilentWorld(t)
	_, task := newRepoTask(t, w.world)
	d, c := w.start(task.ID)
	w.arm(&c)
	require.Equal(t, []string{d.ID}, w.pass(SilentHandoverAfter, w.other))

	w.pass(BackoffBase, w.node, w.other)
	created := w.schedule().Created
	require.Len(t, created, 1)
	require.Equal(t, w.other.ID, w.dispatchOf(created[0]).NodeID)

	w.pass(QueueTimeout, w.node)
	require.Equal(t, DispatchExpired, w.dispatchOf(created[0]).Status)

	for range 7 {
		w.pass(10*time.Minute, w.node)
		require.Empty(t, w.schedule().Created, "the node it left is no choice")
	}
	assert.Equal(t, TaskReady, w.task(task.ID).Status)
	assert.Equal(t, ReasonNoNode, w.task(task.ID).WaitingReason)
	assert.Len(t, w.notices(EscalationUnplaceable), 1)

	_, err := w.s.CreateDispatch(t.Context(), task.ID, w.spec())
	require.ErrorIs(t, err, ErrInvalid, "nor when a coordinator names it")

	third := w.addNode("node_c", 4, "claude")
	w.alive(w.node)
	created = w.schedule().Created
	require.Len(t, created, 1)
	require.Equal(t, third.ID, w.dispatchOf(created[0]).NodeID)

	c = w.begin(created[0])
	require.NoError(t, w.finish(c, Outcome{Class: FailureWorkerError, Result: Result{Summary: "tests failed"}}))
	w.advance(BackoffMax)
	_, err = w.create(task.ID, w.spec())
	require.NoError(t, err, "a replacement started elsewhere, so the node it left is free again")
}

// Scenario (acceptance 3): two nodes with work are silent, which looks like the control plane: nothing ends before
// its hour, and one notice says so. When one is back, the other waits a fresh 17 minutes.
func TestTwoSilentNodesHoldTheHandover(t *testing.T) {
	t.Parallel()

	two := func(t *testing.T) (w *silentWorld, a, b Dispatch, third Node) {
		t.Helper()

		w = newSilentWorld(t)
		third = w.addNode("node_c", 4, "claude")
		a, ca := w.start(w.implement("a").ID)
		b, cb := w.startOn(w.other, w.implement("b").ID)
		w.arm(&ca)
		w.arm(&cb)
		w.heartbeat(ca)

		return w, a, b, third
	}

	t.Run("neither is back", func(t *testing.T) {
		t.Parallel()

		w, a, b, third := two(t)
		require.Empty(t, w.pass(time.Hour, third))
		told := w.notices(EscalationSilentHold)
		require.Len(t, told, 1)
		assert.ElementsMatch(t, []any{"node_a", "node_b"}, told[0]["nodes"])
		assert.Contains(t, strings.Join(w.wakes(), "\n"), "nothing is handed over early")

		assert.ElementsMatch(t, []string{a.ID, b.ID}, w.pass(LeaseDuration+reapStep, third), "their own hour")
		assert.Zero(t, w.nodeSilences(a.TaskID))
		assert.Zero(t, w.nodeSilences(b.TaskID))
		assert.Empty(t, w.notices(EscalationSilentHandover))
	})

	t.Run("one is back", func(t *testing.T) {
		t.Parallel()

		w, a, b, third := two(t)
		require.Empty(t, w.pass(30*time.Minute, third))
		w.connect([]string{a.ID}, Claim{DispatchID: a.ID, Epoch: 1})
		require.Empty(t, w.pass(SilentHandoverAfter, third, w.node))
		assert.Equal(t, []string{b.ID}, w.pass(reapStep, third, w.node), "17 minutes from the pass that saw it back")
		assert.Len(t, w.notices(EscalationSilentHold), 1)
	})

	t.Run("one never is", func(t *testing.T) {
		t.Parallel()

		w := newSilentWorld(t)
		third := w.addNode("node_c", 4, "claude")
		named := w.tasks(NewTask{Ref: "named", Profile: "implementer", Spec: "named", Node: w.node.ID})[0]
		a, _ := w.start(named.ID)
		b, cb := w.startOn(w.other, w.implement("b").ID)
		w.arm(&cb)

		for range 40 * time.Minute / reapStep {
			require.Empty(t, w.pass(reapStep, third))
			w.heartbeat(cb)
		}

		assert.Equal(t, []string{a.ID}, w.pass(77*time.Minute-40*time.Minute-reapStep, third), "its own hour")
		assert.Equal(t, []string{b.ID}, w.pass(reapStep, third), "the hold ended at 60:00")
		assert.Len(t, w.notices(EscalationSilentHold), 1)
	})

	t.Run("told once over a restart", func(t *testing.T) {
		t.Parallel()

		w, _, _, third := two(t)
		require.Empty(t, w.pass(10*time.Minute, third))
		w.restart()
		require.Empty(t, w.pass(10*time.Minute, third))
		assert.Len(t, w.notices(EscalationSilentHold), 1)
	})
}

// Scenario (acceptance 4): a laptop has been away for days with a stop nobody could confirm. It holds up nothing,
// before or after a restart of the control plane.
func TestANodeAwayForDaysHoldsUpNothing(t *testing.T) {
	t.Parallel()

	for name, restarted := range map[string]bool{"the same process": false, "after a restart": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newSilentWorld(t)
			laptop := w.addNode("laptop", 4, "claude")
			away, _ := w.startOn(laptop, w.implement("away").ID)
			require.NoError(t, w.s.write(t.Context(), func(q *store.Queries, now int64) error {
				d, err := q.GetDispatch(t.Context(), away.ID)
				require.NoError(t, err)

				return requestStop(t.Context(), q, now, d)
			}))
			w.pass(LeaseDuration, w.node, w.other)
			require.Equal(t, DispatchStopUnknown, w.dispatchOf(away.ID).Status)
			w.advance(72 * time.Hour)
			w.alive(w.node)
			w.pass(reapStep, w.node, w.other)

			if restarted {
				w.restart()
			}

			d, c := w.start(w.implement("a").ID)
			w.arm(&c)
			require.Empty(t, w.pass(SilentHandoverAfter-reapStep, w.other))
			assert.Equal(t, []string{d.ID}, w.pass(reapStep, w.other))
			assert.Empty(t, w.notices(EscalationSilentHold))
		})
	}
}

// Scenario (acceptance 5): an unknown Dispatch's hour passes while the control plane is down. The first pass after the
// start ends it as today, and the count does not move.
func TestAnHourThatPassedWhileTheControlPlaneWasDownCountsNoSilence(t *testing.T) {
	t.Parallel()

	w := newSilentWorld(t)
	d, c := w.start(w.implement("a").ID)
	w.arm(&c)
	w.pass(LeaseDuration, w.other)
	w.advance(2 * time.Hour)
	w.restart()

	require.Equal(t, []string{d.ID}, w.reap().Lost)
	assert.Equal(t, summaryNodeSilent, w.dispatchOf(d.ID).Result.Summary)
	assert.Zero(t, w.nodeSilences(d.TaskID))
	assert.Equal(t, 1, w.task(d.TaskID).FailureCount)
	assert.Empty(t, w.notices(EscalationSilentHandover))
}

// Scenario (row 5): the control plane was down for 20 minutes. Every node counts as heard at its start, so it ends
// nothing early; a node still silent has stated nothing to this process and keeps the hour.
func TestTheControlPlanesOwnAbsenceIsNoSilence(t *testing.T) {
	t.Parallel()

	w := newSilentWorld(t)
	d, c := w.start(w.implement("a").ID)
	w.arm(&c)
	w.advance(20 * time.Minute)
	w.restart()

	assert.Empty(t, w.pass(30*time.Minute, w.other))
	assert.Equal(t, DispatchUnknown, w.dispatchOf(d.ID).Status)
}

// Scenario (acceptance 7): each of these alone keeps a worker: its node gets no permission, nothing ends before the
// hour, and the node back at 16:00 reattaches it.
func TestWhatKeepsAWorkerFromBeingHandedOver(t *testing.T) {
	t.Parallel()

	implementer := func(w *silentWorld, nt NewTask) (Dispatch, NodeCall) {
		nt.Ref, nt.Profile, nt.Spec = "a", or(nt.Profile, "implementer"), "a"

		return w.start(w.tasks(nt)[0].ID)
	}

	for name, start := range map[string]func(w *silentWorld) (Dispatch, NodeCall){
		"the Task names its node": func(w *silentWorld) (Dispatch, NodeCall) {
			return implementer(w, NewTask{Node: w.node.ID})
		},
		"the other node is drained": func(w *silentWorld) (Dispatch, NodeCall) {
			require.NoError(w.t, w.s.DrainNode(w.t.Context(), w.other.ID))

			return implementer(w, NewTask{})
		},
		"the other node has not the runtime": func(w *silentWorld) (Dispatch, NodeCall) {
			require.NoError(w.t, w.s.NodeHello(w.t.Context(), w.other.ID, Hello{WorktreeRoot: "/srv/wt",
				Runtimes: []RuntimeInfo{{Runtime: "codex"}}}))

			return implementer(w, NewTask{})
		},
		"the other node is too small": func(w *silentWorld) (Dispatch, NodeCall) {
			require.NoError(w.t, w.s.NodeHello(w.t.Context(), w.other.ID, Hello{WorktreeRoot: "/srv/wt",
				Runtimes: []RuntimeInfo{{Runtime: "claude"}},
				System:   SystemInfo{CPUs: 1, MemoryBytes: NodeMemoryFloor}}))

			return implementer(w, NewTask{})
		},
		"the other node takes only work that names it": func(w *silentWorld) (Dispatch, NodeCall) {
			_, err := w.s.UpdateNode(w.t.Context(), w.other.ID, NodeChange{NamedOnly: new(true)})
			require.NoError(w.t, err)

			return implementer(w, NewTask{})
		},
		"a request waits for the owner": func(w *silentWorld) (Dispatch, NodeCall) {
			d, c := implementer(w, NewTask{})
			w.request(d)

			return d, c
		},
		"a request was approved": func(w *silentWorld) (Dispatch, NodeCall) {
			d, c := implementer(w, NewTask{})
			w.answer(w.request(d), true, ScopeOnce)

			return d, c
		},
		"another Task's request was approved for the rest of the Run": func(w *silentWorld) (Dispatch, NodeCall) {
			sibling, cs := w.start(w.implement("sibling").ID)
			w.answer(w.request(sibling), true, ScopeSession)
			require.NoError(w.t, w.finish(cs, success("done")))

			return implementer(w, NewTask{})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newSilentWorld(t)
			d, c := start(w)
			w.keepsItsWorker(d, c)
		})
	}

	t.Run("the worker has a model account of its own", func(t *testing.T) {
		t.Parallel()

		agy, _ := newAgyWorld(t, 1)
		w := &silentWorld{world: agy}
		w.switchOn()
		w.other = w.addNode("node_agy_2", 4, "agy")
		w.tasks(NewTask{Ref: "a", Profile: "agy-worker", Spec: "a"})
		created := w.schedule().Created
		require.Len(t, created, 1)

		d := w.dispatchOf(created[0])
		if d.NodeID == w.other.ID {
			w.other = Node{ID: w.nodeNamed("node_agy")}
		}
		w.node = Node{ID: d.NodeID}
		w.keepsItsWorker(d, w.begin(d.ID))
	})

	t.Run("the node states nothing", func(t *testing.T) {
		t.Parallel()

		w := newSilentWorld(t)
		d, c := implementer(w, NewTask{})
		w.permit()
		require.Equal(t, nodeproto.SilentReleasePermitted, w.heartbeat(c).SilentRelease)
		w.keptUntilItsHour(d, c)
	})
}

func (w *world) nodeNamed(name string) string {
	w.t.Helper()

	nodes, err := w.s.ListNodes(w.t.Context())
	require.NoError(w.t, err)
	i := slices.IndexFunc(nodes, func(n Node) bool { return n.Name == name })
	require.GreaterOrEqual(w.t, i, 0)

	return nodes[i].ID
}

// keepsItsWorker checks that the node gets no permission for the Dispatch and that it is kept, though the node states
// one, as one that got it before the reason appeared would.
func (w *silentWorld) keepsItsWorker(d Dispatch, c NodeCall) {
	w.t.Helper()

	w.permit()
	assert.Empty(w.t, w.heartbeat(c).SilentRelease)
	c.ReleasePermitted = true
	assert.Empty(w.t, w.heartbeat(c).SilentRelease)
	w.keptUntilItsHour(d, c)
}

func (w *silentWorld) keptUntilItsHour(d Dispatch, c NodeCall) {
	w.t.Helper()

	require.Empty(w.t, w.pass(16*time.Minute, w.other))
	got := w.connect([]string{d.ID}, Claim{DispatchID: d.ID, Epoch: c.Epoch})
	require.Equal(w.t, []Disposition{{DispatchID: d.ID, Kind: DispositionReattach}}, got)
	acc, err := w.s.ReattachDispatch(w.t.Context(), w.again(c), "pid:42@1")
	require.NoError(w.t, err)
	c.Epoch = acc.Epoch
	w.heartbeat(c)

	require.Empty(w.t, w.pass(time.Hour, w.other))
	assert.Equal(w.t, []string{d.ID}, w.pass(LeaseDuration, w.other), "the hour, as today")
	assert.Zero(w.t, w.nodeSilences(d.TaskID))
	assert.Empty(w.t, w.notices(EscalationSilentHandover))
}

// Scenario (row 6): the node was permitted and said so, and then something changed while it was silent. The reaper
// tests it all again: the Dispatch keeps its hour.
func TestTheHandoverIsTestedAgainWhenItIsDue(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(w *silentWorld, d Dispatch){
		"a request waits": func(w *silentWorld, d Dispatch) { w.request(d) },
		"a cancel is pending": func(w *silentWorld, d Dispatch) {
			require.NoError(w.t, w.s.CancelTask(w.t.Context(), d.TaskID, AddressOwner))
		},
		"the other node left": func(w *silentWorld, _ Dispatch) {
			require.NoError(w.t, w.s.DrainNode(w.t.Context(), w.other.ID))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newSilentWorld(t)
			d, c := w.start(w.implement("a").ID)
			w.arm(&c)
			w.pass(SilentHandoverAfter-reapStep, w.other)
			change(w, d)
			assert.Empty(t, w.pass(30*time.Minute, w.other))
			assert.Zero(t, w.nodeSilences(d.TaskID))
		})
	}
}

// Scenario (acceptance 8): the Task's second early ending fails it: no third Dispatch. Only the owner's reopen starts
// the count again.
func TestTheSecondNodeSilenceFailsTheTask(t *testing.T) {
	t.Parallel()

	w := newSilentWorld(t)
	task := w.implement("a")
	d, c := w.start(task.ID)
	w.arm(&c)
	require.Equal(t, []string{d.ID}, w.pass(SilentHandoverAfter, w.other))
	w.pass(BackoffBase, w.node, w.other)

	silenced := func() {
		t.Helper()

		created := w.schedule().Created
		require.Len(t, created, 1)
		d := w.dispatchOf(created[0])
		c := w.begin(d.ID)

		away, back := w.node, w.other
		if d.NodeID == w.other.ID {
			away, back = w.other, w.node
		}
		w.alive(away)
		w.alive(back)
		w.permit()
		w.heartbeat(c)
		c.ReleasePermitted = true
		w.heartbeat(c)
		require.Equal(t, []string{d.ID}, w.pass(SilentHandoverAfter, back))
		w.alive(away)
		w.pass(BackoffMax, w.node, w.other)
	}

	silenced()
	assert.Equal(t, TaskFailed, w.task(task.ID).Status)
	assert.Equal(t, "two attempts ended after node silence", w.task(task.ID).Result)
	assert.Equal(t, 2, w.nodeSilences(task.ID))
	assert.Equal(t, 2, w.task(task.ID).FailureCount, "each ending is one ordinary failure too")
	var attempts int
	require.NoError(t, w.db.QueryRowContext(t.Context(), "SELECT attempts FROM tasks WHERE id = ?", task.ID).
		Scan(&attempts))
	assert.Equal(t, 2, attempts)
	assert.Empty(t, w.schedule().Created)
	assert.Contains(t, strings.Join(w.wakes(), "\n"), "Task "+task.ID+" of run "+w.run.ID+" is failed")
	assert.Len(t, w.notices(EscalationSilentHandover), 1, "a Task that failed was not handed over")

	require.NoError(t, w.s.ReopenTask(t.Context(), task.ID, false))
	assert.Equal(t, 2, w.nodeSilences(task.ID), "a coordinator's reopen keeps the count")
	silenced()
	assert.Equal(t, TaskFailed, w.task(task.ID).Status)

	require.NoError(t, w.s.ReopenTask(t.Context(), task.ID, true))
	assert.Zero(t, w.nodeSilences(task.ID), "the owner's resets it")
	silenced()
	assert.Equal(t, TaskReady, w.task(task.ID).Status)
	assert.Equal(t, 1, w.nodeSilences(task.ID))
}

// Scenario (acceptance 9, the reports): the old node wakes after the hand-over. Its worker's finish and beats are
// refused, and its hello is told to release it. The keys and the push evidence are in settledkeys_test.go and
// TestLatePushEvidenceIsRefusedOnlyAfterNodeSilence.
func TestANodeBackAfterTheHandoverIsToldToRelease(t *testing.T) {
	t.Parallel()

	w := newSilentWorld(t)
	d, c := w.start(w.implement("a").ID)
	w.arm(&c)
	require.Equal(t, []string{d.ID}, w.pass(SilentHandoverAfter, w.other))

	require.ErrorIs(t, w.finish(c, success("done")), ErrConflict)
	_, err := w.s.Heartbeat(t.Context(), w.again(c))
	require.ErrorIs(t, err, ErrConflict)
	got := w.connect([]string{d.ID}, Claim{DispatchID: d.ID, Epoch: c.Epoch})
	assert.Equal(t, []Disposition{{DispatchID: d.ID, Kind: DispositionRelease}}, got)
}

// Scenario (acceptance 10): the control plane restarts between the hand-over's commit and its notice. The coordinator
// is told all the same, once.
func TestARestartBeforeTheNoticeStillDeliversIt(t *testing.T) {
	t.Parallel()

	w := newSilentWorld(t)
	d, c := w.start(w.implement("a").ID)
	w.arm(&c)
	require.Equal(t, []string{d.ID}, w.pass(SilentHandoverAfter, w.other))
	w.restart()
	w.wakes()

	var told int
	for _, text := range w.wakes() {
		if strings.Contains(text, "silent") && strings.Contains(text, d.TaskID) {
			told++
		}
	}
	assert.Equal(t, 1, told)
}

// Scenario (acceptance 11, the control plane's side): the other node left after the permission was given, and the
// node released its worker and says hello without it at 16:00. The Dispatch ends there, by today's rules.
func TestAWorkerReleasedForNothingIsRetriedAsToday(t *testing.T) {
	t.Parallel()

	w := newSilentWorld(t)
	d, c := w.start(w.implement("a").ID)
	w.arm(&c)
	require.Empty(t, w.pass(16*time.Minute))
	assert.Empty(t, w.connect(nil))

	got := w.dispatchOf(d.ID)
	assert.Equal(t, FailureLost, got.FailureClass)
	assert.Equal(t, summaryMissingAfterReconnect, got.Result.Summary)
	assert.Zero(t, w.nodeSilences(d.TaskID))
	w.pass(BackoffBase, w.node)
	created := w.schedule().Created
	require.Len(t, created, 1)
	assert.Equal(t, w.node.ID, w.dispatchOf(created[0]).NodeID, "a hello's ending excludes no node")
}

// Scenario (row 4): from the moment a worker asks for a request, its beats permit nothing; after the owner's no the
// next computation permits again.
func TestAPendingRequestWithdrawsThePermissionAtOnce(t *testing.T) {
	t.Parallel()

	w := newSilentWorld(t)
	d, c := w.start(w.implement("a").ID)
	w.arm(&c)

	a := w.request(d)
	assert.Empty(t, w.heartbeat(c).SilentRelease)
	w.permit()
	assert.Empty(t, w.heartbeat(c).SilentRelease)

	w.answer(a, false, "")
	w.permit()
	assert.Equal(t, nodeproto.SilentReleasePermitted, w.heartbeat(c).SilentRelease)
}

// Scenario (row 4, acceptance 7): two Tasks of a Run ask for the same request, so the second waits on the first's
// Approval, or runs on it once the owner approved it. The Approval names the first Task only, yet the second's worker is
// permitted nothing from the moment it asks, by a computation under way either, and stays until its hour. A third Task
// of the Run, which never asked, is permitted all along.
func TestASharedRequestKeepsEachWorkerThatAskedIt(t *testing.T) {
	t.Parallel()

	for name, approved := range map[string]bool{"it is pending": false, "it was approved once": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newSilentWorld(t)
			first, _ := w.start(w.implement("first").ID)
			second, c := w.start(w.implement("second").ID)
			_, never := w.start(w.implement("never").ID)
			asked, _, err := w.s.AskApproval(t.Context(), share(first.ID, "digest"))
			require.NoError(t, err)
			if approved {
				w.answer(asked, true, ScopeOnce)
			}
			w.arm(&c)
			w.arm(&never)

			at := w.s.silent.begin()
			answers, unsettled, err := w.s.releaseAnswers(t.Context(), at)
			require.NoError(t, err)
			require.Contains(t, answers, second.ID)

			got, granted, err := w.s.AskApproval(t.Context(), share(second.ID, "digest"))
			require.NoError(t, err)
			require.Equal(t, asked.ID, got.ID)
			require.Equal(t, approved, granted)
			assert.Empty(t, w.heartbeat(c).SilentRelease, "from the moment it asked")

			w.s.silent.keep(answers, unsettled)
			assert.Empty(t, w.heartbeat(c).SilentRelease, "what the computation read is old")
			w.permit()
			assert.Empty(t, w.heartbeat(c).SilentRelease, "nor does the next one permit it")
			assert.Equal(t, nodeproto.SilentReleasePermitted, w.heartbeat(never).SilentRelease)

			w.restart()
			w.alive(w.other)
			w.permit()
			assert.Empty(t, w.heartbeat(c).SilentRelease, "nor does a new process")
			assert.Equal(t, nodeproto.SilentReleasePermitted, w.heartbeat(never).SilentRelease)

			lost := w.pass(SilentHandoverAfter, w.other)
			assert.Equal(t, []string{never.DispatchID}, lost)
			assert.Equal(t, DispatchUnknown, w.dispatchOf(second.ID).Status)
			assert.Zero(t, w.nodeSilences(second.TaskID))
		})
	}
}

// Scenario (row 4): the owner refuses a request two Tasks asked for. Both are permitted again.
func TestARefusedSharedRequestPermitsBothAgain(t *testing.T) {
	t.Parallel()

	w := newSilentWorld(t)
	first, c1 := w.start(w.implement("first").ID)
	second, c2 := w.start(w.implement("second").ID)
	w.alive(w.other)

	var asked Approval
	for range 2 {
		for _, d := range []Dispatch{first, second} {
			var err error
			asked, _, err = w.s.AskApproval(t.Context(), share(d.ID, "digest"))
			require.NoError(t, err, "asking again is no error")
		}
	}

	w.permit()
	require.Empty(t, w.heartbeat(c1).SilentRelease)
	require.Empty(t, w.heartbeat(c2).SilentRelease)
	w.answer(asked, false, "")
	w.permit()
	assert.Equal(t, nodeproto.SilentReleasePermitted, w.heartbeat(c1).SilentRelease)
	assert.Equal(t, nodeproto.SilentReleasePermitted, w.heartbeat(c2).SilentRelease)
}

// Scenario (row 4): the owner approves one worker's action for the rest of the Run. From then on no Dispatch of the
// Run is permitted, while another Run's is.
func TestAnApprovalForTheRunWithdrawsItsPermissions(t *testing.T) {
	t.Parallel()

	w := newSilentWorld(t)
	d, _ := w.start(w.implement("asks").ID)
	_, sibling := w.start(w.implement("sibling").ID)
	a := w.request(d)

	mine := w.run
	var err error
	w.run, err = w.s.CreateRun(t.Context(), NewRun{Objective: "another", CreatedBy: "pi"})
	require.NoError(t, err)
	_, foreign := w.start(w.implement("foreign").ID)
	w.run = mine

	w.arm(&sibling)
	w.arm(&foreign)
	w.answer(a, true, ScopeSession)

	assert.Empty(t, w.heartbeat(sibling).SilentRelease)
	assert.Equal(t, nodeproto.SilentReleasePermitted, w.heartbeat(foreign).SilentRelease)
	w.permit()
	assert.Empty(t, w.heartbeat(sibling).SilentRelease)
	assert.Equal(t, nodeproto.SilentReleasePermitted, w.heartbeat(foreign).SilentRelease)
}

// Scenario (row 4): a computation has read a Dispatch's facts when a request is recorded, or an approval for the Run
// committed. What it read is old: it brings no permission back.
func TestAComputationBegunBeforeARequestPermitsNothing(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(w *silentWorld, asks, sibling Dispatch, pending Approval){
		"a request is recorded": func(w *silentWorld, _, sibling Dispatch, _ Approval) { w.request(sibling) },
		"an approval for the Run": func(w *silentWorld, _, _ Dispatch, pending Approval) {
			w.answer(pending, true, ScopeSession)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newSilentWorld(t)
			asks, _ := w.start(w.implement("asks").ID)
			sibling, c := w.start(w.implement("sibling").ID)
			pending := w.request(asks)

			var path string
			require.NoError(t, w.db.QueryRowContext(t.Context(),
				"SELECT file FROM pragma_database_list WHERE name = 'main'").Scan(&path))
			changed := false
			read, err := sqlitetest.OpenObserved(t.Context(), sqlite.Config{Path: path}, func(query string) {
				// The first read of a Task's profile comes after the facts of every Dispatch were read.
				if !changed && strings.Contains(query, "name: CurrentProfileVersion") {
					changed = true
					change(w, asks, sibling, pending)
				}
			})
			require.NoError(t, err)
			t.Cleanup(func() { _ = read.Close() })
			w.s = New(w.db, w.clock, w.s.newID, WithReadDB(read), WithSilentHandover(true))

			w.permit()
			require.True(t, changed)
			assert.Empty(t, w.heartbeat(c).SilentRelease)
			w.permit()
			assert.Empty(t, w.heartbeat(c).SilentRelease)
		})
	}
}

// Scenario (row 4): an answer older than a minute, or for another epoch, permits nothing.
func TestAnOldAnswerPermitsNothing(t *testing.T) {
	t.Parallel()

	w := newSilentWorld(t)
	d, c := w.start(w.implement("a").ID)
	assert.Empty(t, w.heartbeat(c).SilentRelease, "no answer yet")
	w.arm(&c)

	w.advance(ReleasePermissionMaxAge)
	assert.Equal(t, nodeproto.SilentReleasePermitted, w.heartbeat(c).SilentRelease)
	w.advance(time.Second)
	assert.Empty(t, w.heartbeat(c).SilentRelease)

	w.alive(w.other)
	w.permit()
	w.loseLease()
	w.connect([]string{d.ID}, Claim{DispatchID: d.ID, Epoch: c.Epoch})
	acc, err := w.s.ReattachDispatch(t.Context(), w.again(c), "pid:42@1")
	require.NoError(t, err)
	c.Epoch = acc.Epoch
	assert.Empty(t, w.heartbeat(c).SilentRelease, "the answer was for the epoch before")
}

// Scenario (row 6): the node was permitted, but its first statement was lost: only the answer went out. The reaper
// waits; the node released its worker, and its hello without it ends the Dispatch.
func TestALostStatementLeavesTheReaperWaiting(t *testing.T) {
	t.Parallel()

	w := newSilentWorld(t)
	d, c := w.start(w.implement("a").ID)
	w.permit()
	require.Equal(t, nodeproto.SilentReleasePermitted, w.heartbeat(c).SilentRelease)

	require.Empty(t, w.pass(30*time.Minute, w.other))
	assert.Equal(t, DispatchUnknown, w.dispatchOf(d.ID).Status)
	w.connect(nil)
	assert.Equal(t, summaryMissingAfterReconnect, w.dispatchOf(d.ID).Result.Summary)
	assert.Zero(t, w.nodeSilences(d.TaskID))
}

// Scenario (row 6): the last beat states a permission that its own answer withdrew. The node may have dropped it, so
// that statement counts for nothing.
func TestAStatementItsAnswerWithdrewCountsForNothing(t *testing.T) {
	t.Parallel()

	w := newSilentWorld(t)
	d, c := w.start(w.implement("a").ID)
	w.arm(&c)
	a := w.request(d)
	require.Empty(t, w.heartbeat(c).SilentRelease)
	w.answer(a, false, "")

	assert.Empty(t, w.pass(30*time.Minute, w.other))
}

// Scenario (row 4): the beat's answer is true only as it is given. The receipt keeps none of it, and a beat sent again
// permits nothing.
func TestABeatSentAgainPermitsNothing(t *testing.T) {
	t.Parallel()

	w := newSilentWorld(t)
	_, c := w.start(w.implement("a").ID)
	w.permit()

	beat := w.again(c)
	first, err := w.s.Heartbeat(t.Context(), beat)
	require.NoError(t, err)
	require.Equal(t, nodeproto.SilentReleasePermitted, first.SilentRelease)
	again, err := w.s.Heartbeat(t.Context(), beat)
	require.NoError(t, err)
	assert.Empty(t, again.SilentRelease)

	var kept int
	require.NoError(t, w.db.QueryRowContext(t.Context(),
		"SELECT count(*) FROM receipts WHERE response LIKE '%silent_release%'").Scan(&kept))
	assert.Zero(t, kept)
}

// Scenario (row 4): the beat reads its answer from memory. With the switch on it runs the statements it runs with the
// switch off, which are those it ran before the switch.
func TestTheBeatRunsNoMoreStatements(t *testing.T) {
	t.Parallel()

	for name, on := range map[string]bool{"off": false, "on": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newSilentWorld(t)
			_, c := w.start(w.implement("a").ID)
			writer, reader := w.observedPools()
			WithSilentHandover(on)(w.s)
			w.permit()
			writer.take()
			reader.take()

			said := w.heartbeat(c).SilentRelease
			assert.Equal(t, map[bool]string{false: nodeproto.SilentReleaseOff, true: nodeproto.SilentReleasePermitted}[on],
				said)
			assert.Equal(t, []string{
				"GetReceipt", "GetDispatch", "TouchNode", "RenewLease", "ListUndeliveredAnswers",
				"ListUndeliveredMessagesOfDispatch", "InsertReceipt",
			}, writer.take())
			assert.Empty(t, reader.take())
		})
	}
}

// Scenario (row 15): the switch is off. Every beat says so, nothing is computed, and a silent node's Dispatch ends at
// its hour with today's breaker, whatever its beats state: no early ending, no count, no notice.
func TestTheSwitchOffChangesNothing(t *testing.T) {
	t.Parallel()

	w := newSilentWorld(t)
	WithSilentHandover(false)(w.s)
	task := w.implement("a")

	for i := range BreakerFailures {
		w.alive(w.node)
		d, c := w.start(task.ID)
		w.permit()
		assert.Equal(t, nodeproto.SilentReleaseOff, w.heartbeat(c).SilentRelease)
		c.ReleasePermitted = true
		assert.Equal(t, nodeproto.SilentReleaseOff, w.heartbeat(c).SilentRelease)

		require.Empty(t, w.pass(time.Hour+LeaseDuration-reapStep, w.other))
		require.Equal(t, []string{d.ID}, w.pass(reapStep, w.other))
		assert.Equal(t, summaryNodeSilent, w.dispatchOf(d.ID).Result.Summary)
		assert.Equal(t, i+1, w.task(task.ID).FailureCount)
		w.advance(BackoffMax)
	}

	assert.Equal(t, TaskFailed, w.task(task.ID).Status)
	assert.Equal(t, "3 failed attempts; the last: lost", w.task(task.ID).Result)
	assert.Zero(t, w.nodeSilences(task.ID))
	assert.Empty(t, w.notices(EscalationSilentHandover))
	assert.Empty(t, w.notices(EscalationSilentHold))
}

// Scenario (row 5): someone sets the control plane's wall clock an hour forward. The nodes were heard seconds ago on
// the monotonic clock, so nothing is handed over; and a wall clock that stands still delays nothing.
func TestAStepOfTheWallClockIsNoSilence(t *testing.T) {
	t.Parallel()

	w := newSilentWorld(t)
	mono := time.Duration(0)
	w.s.silent.mono = func() time.Duration { return mono }
	d, c := w.start(w.implement("a").ID)
	w.arm(&c)

	step := func(wall, monotonic time.Duration) []string {
		w.advance(wall)
		mono += monotonic
		w.alive(w.other)
		w.permit()

		return w.reap().Lost
	}

	require.Empty(t, step(30*time.Minute, time.Second))
	require.Equal(t, DispatchUnknown, w.dispatchOf(d.ID).Status)
	require.Empty(t, step(0, SilentHandoverAfter-2*time.Second))
	assert.Equal(t, []string{d.ID}, step(0, time.Second))
}

// Scenario (row 7): a Task ran on node_b, then on node_a, and the wall clock is set back two hours before node_a falls
// silent. The Dispatch on node_b started later by that clock than the hand-over, but it is no replacement: the Task
// does not go back to node_a.
func TestAStepBackOfTheWallClockBringsNoNodeBack(t *testing.T) {
	t.Parallel()

	w := newSilentWorld(t)
	start, stepped := w.clock.now, time.Duration(0)
	w.s.silent.mono = func() time.Duration { return w.clock.now.Sub(start) + stepped }
	task := w.implement("a")
	_, c := w.startOn(w.other, task.ID)
	require.NoError(t, w.finish(c, Outcome{Class: FailureWorkerError, Result: Result{Summary: "tests failed"}}))
	w.advance(BackoffMax)
	d, c := w.startOn(w.node, task.ID)

	stepped = 2 * time.Hour
	w.advance(-stepped)
	w.arm(&c)
	require.Equal(t, []string{d.ID}, w.pass(SilentHandoverAfter, w.other))

	w.pass(BackoffMax, w.node)
	require.Empty(t, w.schedule().Created, "the node it left is no choice")
	w.alive(w.other)
	created := w.schedule().Created
	require.Len(t, created, 1)
	assert.Equal(t, w.other.ID, w.dispatchOf(created[0]).NodeID)
}

// Scenario (row 4): the computation runs every 30 s beside years of history. Each of its reads, and those the reaper and
// the scheduler gained, finds its rows by an index.
func TestTheHandoversReadsUseTheirIndexes(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openMigrated(t)

	for name, tt := range map[string]struct {
		read func(q *store.Queries) error
		uses []string
	}{
		"UnsettledWork": {read: func(q *store.Queries) error {
			_, err := q.UnsettledWork(ctx, store.UnsettledWorkParams{Statuses: activeDispatchStatuses()})

			return err
		}, uses: []string{"SEARCH d USING INDEX dispatches_status", "SEARCH a USING INDEX approvals_run (run_id=?)",
			"SEARCH t USING PRIMARY KEY (approval_id=? AND task_id=?)"}},
		"NodesWithWork": {read: func(q *store.Queries) error {
			_, err := q.NodesWithWork(ctx, activeDispatchStatuses())

			return err
		}, uses: []string{"SEARCH d USING INDEX dispatches_status"}},
		"NodesHandedOverFrom": {read: func(q *store.Queries) error {
			_, err := q.NodesHandedOverFrom(ctx, store.NodesHandedOverFromParams{
				HandedOver: summarySilentHandover, TaskIds: []string{"tsk_1", "tsk_2"},
			})

			return err
		}, uses: []string{"SEARCH d USING INDEX dispatches_task_created", "SEARCH s USING INDEX dispatches_task_created"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			rec := &queryRecorder{DB: db}
			require.NoError(t, tt.read(store.New(rec)))
			plan := queryPlan(ctx, t, db, rec.query, rec.args...)
			assert.NotContains(t, plan, "SCAN", plan)
			for _, use := range tt.uses {
				assert.Contains(t, plan, use, plan)
			}
		})
	}
}

// Scenario: a database of the release before, with a Task under way, is upgraded. Its count starts at 0, the triggers
// the VPA reads by stay, and going back drops only the count.
func TestNodeSilencesStartAtZeroAfterAnUpgrade(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	version := migrationVersion(t, "_task_node_silences.sql")
	db, p := databaseAt(t, version-1)
	_, err := db.ExecContext(ctx, `
		INSERT INTO runs (id, objective, status, created_by, created_at, updated_at)
		VALUES ('run_1', 'o', 'open', 'owner', 1, 1);
		INSERT INTO tasks (id, run_id, position, profile, spec, status, created_at, updated_at)
		VALUES ('tsk_1', 'run_1', 0, 'implementer', 'a', 'running', 1, 1);`)
	require.NoError(t, err)

	triggers := func() (n int) {
		require.NoError(t, db.QueryRowContext(ctx,
			"SELECT count(*) FROM sqlite_master WHERE type = 'trigger'").Scan(&n))

		return n
	}
	before := triggers()

	upOne(t, p, version)

	var n int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT node_silences FROM tasks WHERE id = 'tsk_1'").Scan(&n))
	assert.Zero(t, n)
	assert.Equal(t, before, triggers())

	_, err = p.Down(ctx)
	require.NoError(t, err)
	require.Error(t, db.QueryRowContext(ctx, "SELECT node_silences FROM tasks").Scan(&n))
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM tasks").Scan(&n))
	assert.Equal(t, 1, n)
}
