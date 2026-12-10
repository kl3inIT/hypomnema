package orchestration

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/secretmask"
)

// The scenarios of issue #2261: a node that answers and fails every start (node_a, whose binary is gone) and a
// second, healthy node (node_b). A failed start sends the retry to another node; it counts against the node only once
// the same Task started elsewhere, and three such Tasks in a row mark the node.

// startError is what the incident's node said of every start (2026-12-05).
const startError = "fork/exec /home/hypnode/.hypomnema-node/bin/hypomnema-node: no such file or directory"

// startWorld is a world with node_a, a healthy node_b and the node marks the owner is told of.
type startWorld struct {
	*world
	b     Node
	marks []NodeMark
}

func newStartWorld(t *testing.T) *startWorld {
	t.Helper()

	w := &startWorld{world: newSchedWorld(t)}
	w.b = w.addNode("node_b", 4, "claude")
	w.s.WithNodeMarks(func(_ context.Context, m NodeMark) { w.marks = append(w.marks, m) })

	return w
}

// dispatchOn creates a Dispatch of the Task in a new Conversation on node n.
func (w *world) dispatchOn(n Node, taskID string) Dispatch {
	w.t.Helper()

	w.alive(n)
	d, err := w.s.CreateDispatch(w.t.Context(), taskID, DispatchSpec{
		NodeID: n.ID, Worktree: "/srv/wt/a", Runtime: "claude", AccountRef: profilestore.GatewayAccountRef,
	})
	require.NoError(w.t, err)

	return d
}

// failStart has the node take d and say its worker never started, a second after what came before.
func (w *world) failStart(d Dispatch) {
	w.t.Helper()

	w.advance(time.Second)
	c := w.accept(d)
	require.NoError(w.t, w.finish(c, Outcome{Class: FailureStartFailed, Result: Result{Summary: startError}}))
}

// startedOn has the node take d and start its worker.
func (w *world) startedOn(d Dispatch) NodeCall {
	w.t.Helper()

	c := w.accept(d)
	require.NoError(w.t, w.s.ReportStarted(w.t.Context(), w.again(c), "pid:42@1", "sess_1"))

	return c
}

// retry waits out the back-off of the failures so far and runs one pass of the scheduler.
func (w *startWorld) retry() []Dispatch {
	w.t.Helper()

	w.advance(3 * BackoffBase)
	w.aliveAll(w.b)

	var out []Dispatch
	for _, id := range w.schedule().Created {
		out = append(out, w.dispatchOf(id))
	}

	return out
}

// provenFailure is a Task whose start fails on node_a and whose retry starts on node_b.
func (w *startWorld) provenFailure(spec string) Task {
	w.t.Helper()

	task := w.tasks(NewTask{Ref: spec, Profile: "implementer", Spec: spec})[0]
	w.failStart(w.dispatchOn(w.node, task.ID))

	retried := w.retry()
	require.Len(w.t, retried, 1)
	require.Equal(w.t, w.b.ID, retried[0].NodeID, "the retry of %s avoids node_a", spec)
	c := w.startedOn(retried[0])
	require.NoError(w.t, w.finish(c, success("done")))

	return task
}

func (w *world) nodeRow(n Node) Node {
	w.t.Helper()

	got, err := w.s.GetNode(w.t.Context(), n.ID)
	require.NoError(w.t, err)

	return got
}

// Case 1: the retry of a failed start lands on the healthy node; the first Conversation, which never had a session,
// is closed never_started; the Task's failure is taken back once it runs there.
func TestAFailedStartIsRetriedOnAnotherNode(t *testing.T) {
	t.Parallel()

	w := newStartWorld(t)
	task := w.tasks(specs(1)...)[0]
	first := w.dispatchOn(w.node, task.ID)
	w.failStart(first)

	conv := w.conversation(first.ConversationID)
	assert.Equal(t, ConversationClosed, conv.Status)
	assert.Equal(t, CloseNeverStarted, conv.CloseReason)
	assert.Equal(t, 1, w.task(task.ID).FailureCount, "counted at once: nobody knows yet whose fault it is")

	retried := w.retry()
	require.Len(t, retried, 1)
	assert.Equal(t, w.b.ID, retried[0].NodeID)
	assert.NotEqual(t, first.ConversationID, retried[0].ConversationID)
	assert.False(t, retried[0].Recovery)

	w.startedOn(retried[0])
	assert.Equal(t, 0, w.task(task.ID).FailureCount, "taken back: the Task started on another node")
	assert.Nil(t, w.nodeRow(w.node).UnavailableAt, "one proven failure does not mark the node")
}

// Case 2: three Tasks in a row fail on node_a and start on node_b. node_a is marked start_failed, a fourth Task goes
// straight to node_b, and the owner is told once.
func TestThreeProvenFailedStartsMarkTheNode(t *testing.T) {
	t.Parallel()

	w := newStartWorld(t)
	for i := range StartFailuresBeforeUnavailable {
		w.provenFailure(fmt.Sprintf("t%d", i))
	}

	n := w.nodeRow(w.node)
	require.NotNil(t, n.UnavailableAt)
	assert.Equal(t, UnavailableStartFailed, n.UnavailableReason)

	require.Len(t, w.marks, 1, "told once")
	assert.Equal(t, NodeMark{
		NodeID: w.node.ID, Node: "node_a", Reason: UnavailableStartFailed, Tasks: StartFailuresBeforeUnavailable,
		LastError: startError,
	}, w.marks[0])

	_, err := w.s.CreateDispatch(t.Context(), w.tasks(NewTask{Ref: "x", Profile: "implementer", Spec: "x"})[0].ID,
		w.spec())
	require.ErrorIs(t, err, ErrUnavailable, "node_a is given nothing")

	created := w.retry()
	require.Len(t, created, 1)
	assert.Equal(t, w.b.ID, created[0].NodeID)
	assert.Len(t, w.marks, 1, "told once")
}

// Case 3: the 2026-12-05 incident replayed with one more node that could run the Tasks: 4 Tasks given to the broken
// node while it takes work. No Task fails, 3 starts fail instead of 12, the node is marked at the third.
func TestTheIncidentLosesNoTask(t *testing.T) {
	t.Parallel()

	w := newStartWorld(t)
	var tasks []Task
	failedStarts := 0

	for i := range 4 {
		task := w.tasks(NewTask{Ref: "x", Profile: "implementer", Spec: fmt.Sprintf("t%d", i)})[0]
		tasks = append(tasks, task)
		w.alive(w.node)
		if d, err := w.s.CreateDispatch(t.Context(), task.ID, w.spec()); err == nil {
			w.failStart(d)
			failedStarts++
		} else {
			require.ErrorIs(t, err, ErrUnavailable)
		}

		for _, d := range w.retry() {
			require.Equal(t, w.b.ID, d.NodeID)
			c := w.startedOn(d)
			require.NoError(t, w.finish(c, success("done")))
		}
	}

	assert.Equal(t, StartFailuresBeforeUnavailable, failedStarts)
	for _, task := range tasks {
		assert.Equal(t, TaskSucceeded, w.task(task.ID).Status, task.Spec)
	}

	assert.Equal(t, UnavailableStartFailed, w.nodeRow(w.node).UnavailableReason)
}

// Case 4: Tasks that fail on their own (a failing test and a model's error, both worker_error, a rate limit, a
// refused sign-in, the owner's cancel) never mark the node, however many, even when each then starts on another node.
func TestFailuresThatAreNotTheNodesMarkNothing(t *testing.T) {
	t.Parallel()

	w := newStartWorld(t)
	outcomes := []Outcome{
		{Class: FailureWorkerError, Result: Result{Summary: "tests failed"}},
		{Class: FailureWorkerError, Result: Result{Summary: "the model's run failed"}},
		{Class: FailureRateLimited, Result: Result{Summary: "rate limited"}},
		{Class: FailureNeedsAuth, Result: Result{Summary: "sign in again"}},
	}

	for i := range 2 {
		for j, o := range outcomes {
			task := w.tasks(NewTask{Ref: "x", Profile: "implementer", Spec: fmt.Sprintf("%d-%d", i, j)})[0]
			d := w.dispatchOn(w.node, task.ID)
			c := w.accept(d)

			if o.Class == FailureWorkerError {
				require.NoError(t, w.s.ReportStarted(t.Context(), w.again(c), "pid:42@1", "sess_1"))
			}

			require.NoError(t, w.finish(c, o))
			w.advance(RateLimitCooldown + 3*BackoffBase)

			if w.task(task.ID).Status == TaskReady {
				c := w.startedOn(w.dispatchOn(w.b, task.ID))
				require.NoError(t, w.finish(c, success("done")))
			}
		}

		task := w.tasks(NewTask{Ref: "x", Profile: "implementer", Spec: fmt.Sprintf("cancel-%d", i)})[0]
		c := w.accept(w.dispatchOn(w.node, task.ID))
		require.NoError(t, w.s.CancelTask(t.Context(), task.ID))
		require.NoError(t, w.s.ReportStopped(t.Context(), w.again(c)))
	}

	n := w.nodeRow(w.node)
	assert.Nil(t, n.UnavailableAt)
	assert.Empty(t, n.UnavailableReason)
	assert.Empty(t, w.marks)
}

// Case 5: a Task that fails to start on both nodes proves nothing about either: it fails at the breaker with today's
// reason, and neither node is marked.
func TestATaskThatStartsNowhereMarksNoNode(t *testing.T) {
	t.Parallel()

	w := newStartWorld(t)
	task := w.tasks(specs(1)...)[0]
	w.failStart(w.dispatchOn(w.node, task.ID))

	nodes := []string{w.node.ID}
	for w.task(task.ID).Status != TaskFailed {
		retried := w.retry()
		require.Len(t, retried, 1)
		nodes = append(nodes, retried[0].NodeID)
		w.failStart(retried[0])
	}

	require.Len(t, nodes, BreakerFailures)
	assert.Equal(t, w.b.ID, nodes[1], "the first retry avoids node_a")
	assert.Equal(t, fmt.Sprintf("%d failed attempts; the last: %s", BreakerFailures, FailureStartFailed),
		w.task(task.ID).Result)
	assert.Nil(t, w.nodeRow(w.node).UnavailableAt)
	assert.Nil(t, w.nodeRow(w.b).UnavailableAt)
	assert.Empty(t, w.marks)
}

// Case 6: a successful start on the node ends the row, and a Dispatch it accepted before it was marked, starting
// there, clears the mark.
func TestAStartOnTheNodeEndsTheRowAndClearsTheMark(t *testing.T) {
	t.Parallel()

	w := newStartWorld(t)
	w.provenFailure("a1")
	w.provenFailure("a2")

	ok := w.tasks(NewTask{Ref: "ok", Profile: "implementer", Spec: "ok"})[0]
	w.startedOn(w.dispatchOn(w.node, ok.ID))
	w.provenFailure("a3")
	assert.Nil(t, w.nodeRow(w.node).UnavailableAt, "the start on node_a ended the row")

	pending := w.tasks(NewTask{Ref: "p", Profile: "implementer", Spec: "p"})[0]
	c := w.accept(w.dispatchOn(w.node, pending.ID))
	w.provenFailure("a4")
	w.provenFailure("a5")
	require.Equal(t, UnavailableStartFailed, w.nodeRow(w.node).UnavailableReason)

	require.NoError(t, w.s.ReportStarted(t.Context(), w.again(c), "pid:43@1", "sess_2"))
	n := w.nodeRow(w.node)
	assert.Nil(t, n.UnavailableAt)
	assert.Empty(t, n.UnavailableReason)
	require.Len(t, w.marks, 2)
	assert.Equal(t, NodeMark{NodeID: w.node.ID, Node: "node_a", Reason: UnavailableStartFailed, Cleared: true,
		By: ClearedByStart}, w.marks[1])
}

// Case 7: a hello and the owner's nodes resume clear the mark; the row is not forgotten, so the next proven failure
// marks the node again.
func TestAHelloOrAResumeClearsTheMarkUntilTheNextProvenFailure(t *testing.T) {
	t.Parallel()

	w := newStartWorld(t)
	for i := range StartFailuresBeforeUnavailable {
		w.provenFailure(fmt.Sprintf("t%d", i))
	}

	require.NoError(t, w.s.NodeHello(t.Context(), w.node.ID, Hello{
		WorktreeRoot: "/srv/wt", Runtimes: []RuntimeInfo{{Runtime: "claude"}},
	}))
	assert.Nil(t, w.nodeRow(w.node).UnavailableAt)

	w.provenFailure("after-hello")
	assert.Equal(t, UnavailableStartFailed, w.nodeRow(w.node).UnavailableReason)

	require.NoError(t, w.s.ResumeNode(t.Context(), w.node.ID, ByServer("")))
	assert.Nil(t, w.nodeRow(w.node).UnavailableAt)

	w.provenFailure("after-resume")
	assert.Equal(t, UnavailableStartFailed, w.nodeRow(w.node).UnavailableReason)

	var told []string
	for _, m := range w.marks {
		told = append(told, fmt.Sprintf("%t %s", m.Cleared, m.By))
	}
	assert.Equal(t, []string{"false ", "true hello", "false ", "true resume", "false "}, told)
}

// Case 8: with one node only, the retry goes back to it, the Task fails at the breaker, and the node is not marked.
func TestWithOneNodeTheRetryStaysAndNothingIsMarked(t *testing.T) {
	t.Parallel()

	w := newSchedWorld(t)
	task := w.tasks(specs(1)...)[0]
	first := w.dispatch(task.ID)
	w.failStart(first)
	assert.Equal(t, CloseNeverStarted, w.conversation(first.ConversationID).CloseReason)

	for w.task(task.ID).Status != TaskFailed {
		w.advance(3 * BackoffBase)
		w.alive(w.node)
		created := w.schedule().Created
		require.Len(t, created, 1)
		d := w.dispatchOf(created[0])
		require.Equal(t, w.node.ID, d.NodeID)
		w.failStart(d)
	}

	assert.Equal(t, fmt.Sprintf("%d failed attempts; the last: %s", BreakerFailures, FailureStartFailed),
		w.task(task.ID).Result)
	assert.Nil(t, w.nodeRow(w.node).UnavailableAt)
}

// Case 9: the other node is full. The Task waits for it (nodes_full) instead of going back to the node where its
// start failed, and starts there once it has room.
func TestTheRetryWaitsForTheOtherNodeWhenItIsFull(t *testing.T) {
	t.Parallel()

	w := newSchedWorld(t)
	b := w.addNode("node_b", 1, "claude")
	busy := w.tasks(NewTask{Ref: "busy", Profile: "implementer", Spec: "busy"})[0]
	c := w.startedOn(w.dispatchOn(b, busy.ID))

	task := w.tasks(NewTask{Ref: "t", Profile: "implementer", Spec: "t"})[0]
	w.failStart(w.dispatchOn(w.node, task.ID))

	w.advance(3 * BackoffBase)
	w.aliveAll(b)
	assert.Empty(t, w.schedule().Created)
	got := w.task(task.ID)
	assert.Equal(t, TaskReady, got.Status)
	assert.Equal(t, ReasonNodesFull, got.WaitingReason)

	require.NoError(t, w.finish(c, success("done")))
	w.aliveAll(b)
	created := w.schedule().Created
	require.Len(t, created, 1)
	assert.Equal(t, b.ID, w.dispatchOf(created[0]).NodeID)
}

// Case 10: a Conversation that holds work (a follow-up of a Task that ran on node_a) stays on its node after a failed
// start; once node_a is marked, the Task waits for it (no_node) instead of moving.
func TestAConversationThatHoldsWorkStaysOnItsNode(t *testing.T) {
	t.Parallel()

	w := newStartWorld(t)
	task := w.tasks(NewTask{Ref: "f", Profile: "implementer", Spec: "f"})[0]
	c := w.startedOn(w.dispatchOn(w.node, task.ID))
	require.NoError(t, w.finish(c, success("done")))

	_, err := w.s.FollowUpTask(t.Context(), task.ID, AddressOwner, "also update the README")
	require.NoError(t, err)

	created := w.retry()
	require.Len(t, created, 1)
	followUp := created[0]
	require.Equal(t, w.node.ID, followUp.NodeID)
	w.failStart(followUp)
	assert.Equal(t, ConversationOpen, w.conversation(followUp.ConversationID).Status)

	// Proven by hand, without a pass of the scheduler, which would place the follow-up again first.
	for i := range StartFailuresBeforeUnavailable {
		other := w.tasks(NewTask{Ref: "x", Profile: "implementer", Spec: fmt.Sprintf("t%d", i)})[0]
		w.failStart(w.dispatchOn(w.node, other.ID))
		w.advance(3 * BackoffBase)
		c := w.startedOn(w.dispatchOn(w.b, other.ID))
		require.NoError(t, w.finish(c, success("done")))
	}
	require.Equal(t, UnavailableStartFailed, w.nodeRow(w.node).UnavailableReason)

	for range 2 {
		for _, d := range w.retry() {
			assert.NotEqual(t, task.ID, d.TaskID, "the follow-up does not leave node_a")
		}
	}

	got := w.task(task.ID)
	assert.Equal(t, TaskReady, got.Status)
	assert.Equal(t, ReasonNoNode, got.WaitingReason)
}

// Case 11, the orchestration's part: the last error the owner is told of was masked when the node reported it, so a
// vault value a start printed is not in it.
func TestAMarkSaysTheLastErrorMasked(t *testing.T) {
	t.Parallel()

	w := newStartWorld(t)
	mask := secretmask.New()
	w.s.mask = mask
	mask.Add(fakeVaultValue)

	w.provenFailure("t0")
	w.provenFailure("t1")

	task := w.tasks(NewTask{Ref: "x", Profile: "implementer", Spec: "t2"})[0]
	w.advance(time.Second)
	c := w.accept(w.dispatchOn(w.node, task.ID))
	require.NoError(t, w.finish(c, Outcome{Class: FailureStartFailed, Result: Result{
		Summary: "git clone https://x-access-token:" + fakeVaultValue + "@github.com/o/r: connection refused",
	}}))

	retried := w.retry()
	require.Len(t, retried, 1)
	w.startedOn(retried[0])

	require.Len(t, w.marks, 1)
	assert.NotContains(t, w.marks[0].LastError, fakeVaultValue)
	assert.Contains(t, w.marks[0].LastError, "connection refused")
}

// Scenario: issue #2374. When two failed starts on the same node overlap, the mark reports the error of the one that
// failed last (settled_at), not the one created last (created_at).
func TestAMarkSaysTheErrorOfTheLastStartToFail(t *testing.T) {
	t.Parallel()

	w := newStartWorld(t)
	w.provenFailure("t0")

	t1 := w.tasks(NewTask{Ref: "x", Profile: "implementer", Spec: "t1"})[0]
	t2 := w.tasks(NewTask{Ref: "x", Profile: "implementer", Spec: "t2"})[0]

	// d1 is created before d2, but d2 fails before d1 does.
	d1 := w.dispatchOn(w.node, t1.ID)
	w.advance(time.Second)
	d2 := w.dispatchOn(w.node, t2.ID)

	w.advance(time.Second)
	c2 := w.accept(d2)
	require.NoError(t, w.finish(c2, Outcome{Class: FailureStartFailed, Result: Result{Summary: "failed first"}}))

	w.advance(time.Second)
	c1 := w.accept(d1)
	require.NoError(t, w.finish(c1, Outcome{Class: FailureStartFailed, Result: Result{Summary: "failed last"}}))

	w.advance(3 * BackoffBase)
	w.startedOn(w.dispatchOn(w.b, t1.ID))
	w.startedOn(w.dispatchOn(w.b, t2.ID))

	require.Len(t, w.marks, 1)
	assert.Equal(t, "failed last", w.marks[0].LastError)
}
