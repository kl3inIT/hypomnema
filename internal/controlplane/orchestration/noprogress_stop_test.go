package orchestration

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// noProgress is one of the reaper's two limits on a worker that makes no progress, and how a Dispatch past it ends once
// its stop is confirmed.
type noProgress struct {
	name     string
	limit    time.Duration
	worked   bool // the worker made progress once, so only the long limit applies
	class    FailureClass
	summary  string
	failures int
	next     string
}

var noProgressLimits = []noProgress{
	{name: "five minutes since its start", limit: WorkerErrorFirstProgress, class: FailureWorkerError,
		summary: summaryFirstPromptTimeout, next: "claude-subscription/claude-opus-5-5"},
	{name: "four hours", limit: ZombieNoProgressAfter, worked: true, class: FailureLost,
		summary: summaryZombieNoProgress, failures: 1, next: "codex-subscription/gpt-6.2-sol"},
}

// quiet runs a Task's worker past the limit, its lease kept, and runs the reaper.
func (l noProgress) quiet(t *testing.T) (*world, Dispatch, NodeCall) {
	t.Helper()

	w := fiveEntryWorld(t)
	w.tasks(NewTask{Ref: "quiet", Kind: "broad", Spec: "work"})
	created := w.schedule().Created
	require.Len(t, created, 1)
	d := w.dispatchOf(created[0])
	c := w.begin(d.ID)
	if l.worked {
		w.advance(time.Second)
		w.tools(d, working("ls"))
	}

	for elapsed := time.Duration(0); elapsed < l.limit; elapsed += time.Minute {
		w.advance(time.Minute)
		w.heartbeat(c)
		w.alive(w.node)
	}
	w.reap()

	return w, d, c
}

// ended checks that the Dispatch ended as the limit has it, and that the next worker is told of the one before.
func (l noProgress) ended(t *testing.T, w *world, d Dispatch) {
	t.Helper()

	got := w.dispatchOf(d.ID)
	assert.Equal(t, DispatchFailed, got.Status)
	assert.Equal(t, l.class, got.FailureClass)
	require.NotNil(t, got.Result)
	assert.Equal(t, l.summary, got.Result.Summary)
	assert.Equal(t, CloseInterrupted, w.conversation(d.ConversationID).CloseReason)
	assert.Equal(t, TaskReady, w.task(d.TaskID).Status)
	assert.Equal(t, l.failures, w.task(d.TaskID).FailureCount)

	w.advance(BackoffMax)
	w.alive(w.node)
	created := w.schedule().Created
	require.Len(t, created, 1)
	next := w.dispatchOf(created[0])
	assert.Equal(t, l.next, next.Model)
	assert.True(t, next.Recovery)

	p, err := w.s.NodePending(t.Context(), w.node.ID)
	require.NoError(t, err)
	require.Len(t, p.Offers, 1)
	assert.Contains(t, p.Offers[0].Spec, recoveryIntro)
	assert.NotContains(t, p.Offers[0].Spec, handoffIntro)
}

// waitsForTheStop checks that the Task is not ready and gets no other worker.
func (w *world) waitsForTheStop(d Dispatch) {
	w.t.Helper()

	assert.NotEqual(w.t, TaskReady, w.task(d.TaskID).Status)
	w.alive(w.node)
	assert.Empty(w.t, w.schedule().Created, "nothing is scheduled beside a worker that may run")
}

func eachNoProgress(t *testing.T, test func(t *testing.T, l noProgress)) {
	t.Helper()

	for _, l := range noProgressLimits {
		t.Run(l.name, func(t *testing.T) {
			t.Parallel()
			test(t, l)
		})
	}
}

// Scenario (issue #2956): a worker makes no progress past a limit. The reaper asks its node to stop it and ends
// nothing: until the stop is confirmed the Task gets no other worker, and a further pass changes nothing. Whatever
// says that the worker ended confirms the stop, and the Dispatch then ends as its limit has it. A node of a release
// that does not say which exits it confirmed is taken at its word while the stop is in time, as at any stop.
func TestAWorkerWithoutProgressIsStoppedBeforeTheNextOneStarts(t *testing.T) {
	t.Parallel()

	for name, confirm := range map[string]func(w *world, c NodeCall) error{
		"stopped": func(w *world, c NodeCall) error { return w.s.ReportStopped(w.t.Context(), w.again(c)) },
		"exited":  func(w *world, c NodeCall) error { return w.s.ReportExited(w.t.Context(), w.again(c)) },
		// As after the reap before this issue: a result that comes past the limit is not taken.
		"finished": func(w *world, c NodeCall) error { return w.finish(c, success("done after all")) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			eachNoProgress(t, func(t *testing.T, l noProgress) {
				w, d, c := l.quiet(t)

				stopping := w.dispatchOf(d.ID)
				require.Equal(t, DispatchStopping, stopping.Status)
				assert.Nil(t, stopping.Result)
				p, err := w.s.NodePending(t.Context(), w.node.ID)
				require.NoError(t, err)
				assert.Equal(t, []StopRequest{{DispatchID: d.ID, Epoch: c.Epoch}}, p.Stops)
				w.waitsForTheStop(d)

				w.advance(StopTimeout / 2)
				w.reap()
				assert.Equal(t, stopping, w.dispatchOf(d.ID), "a second pass leaves the stop as it is")

				require.NoError(t, confirm(w, c))
				l.ended(t, w, d)
			})
		})
	}
}

// Scenario (issue #2956): the stop is not confirmed, as the worker does not end or the node goes silent and comes back.
// The Dispatch is stop_unknown and the Task gets no other worker, however long it takes. An exit that an older node
// does not confirm changes nothing; the node keeps the Dispatch and is asked again, and its confirmation ends the
// Dispatch as the limit has it.
func TestAWorkerWithoutProgressWhoseStopIsNotConfirmedKeepsItsTask(t *testing.T) {
	t.Parallel()

	for name, unconfirmed := range map[string]func(w *world, c NodeCall){
		"the worker does not end": func(w *world, c NodeCall) {
			require.True(w.t, w.heartbeat(c).StopRequested)
			w.advance(StopTimeout)
			w.reap()
		},
		"the node goes silent": func(w *world, _ NodeCall) { w.loseLease() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			eachNoProgress(t, func(t *testing.T, l noProgress) {
				w, d, c := l.quiet(t)
				unconfirmed(w, c)
				require.Equal(t, DispatchStopUnknown, w.dispatchOf(d.ID).Status)

				w.advance(2 * UnknownTimeout)
				w.reap()
				assert.Equal(t, DispatchStopUnknown, w.dispatchOf(d.ID).Status)
				w.waitsForTheStop(d)
				require.ErrorIs(t, w.s.ReportExited(t.Context(), w.again(c)), ErrConflict)

				got, err := w.s.NodeConnect(t.Context(), w.node.ID, Hello{Held: []string{d.ID}, ListsHeld: true},
					[]Claim{{DispatchID: d.ID, Epoch: c.Epoch}})
				require.NoError(t, err)
				assert.Equal(t, []Disposition{{DispatchID: d.ID, Kind: DispositionRetain}}, got.Dispositions)
				assert.True(t, w.heartbeat(c).StopRequested, "the stop is asked again")
				w.waitsForTheStop(d)

				exited := w.again(c)
				exited.ConfirmsExits = true
				require.NoError(t, w.s.ReportExited(t.Context(), exited))
				assert.Equal(t, l.class, w.dispatchOf(d.ID).FailureClass)
				assert.Equal(t, TaskReady, w.task(d.TaskID).Status)
				assert.Equal(t, l.failures, w.task(d.TaskID).FailureCount)
			})
		})
	}
}

// Scenario (issue #2956): the node restarts while the stop is pending. It claims the worker and keeps it, to be stopped
// again; a hello that leaves it out proves no stop, so the Task still waits.
func TestANodeThatRestartsDuringANoProgressStopKeepsTheWorker(t *testing.T) {
	t.Parallel()

	eachNoProgress(t, func(t *testing.T, l noProgress) {
		w, d, c := l.quiet(t)

		got := w.connect([]string{d.ID}, Claim{DispatchID: d.ID, Epoch: c.Epoch})
		assert.Equal(t, []Disposition{{DispatchID: d.ID, Kind: DispositionRetain}}, got)
		p, err := w.s.NodePending(t.Context(), w.node.ID)
		require.NoError(t, err)
		assert.Equal(t, []StopRequest{{DispatchID: d.ID, Epoch: c.Epoch}}, p.Stops)

		w.connect(nil)
		assert.Equal(t, DispatchStopping, w.dispatchOf(d.ID).Status)
		w.waitsForTheStop(d)
	})
}

// Scenario (issue #2956): the worker finished before it saw the stop, and its report comes once the stop was given up
// on: its result is kept, and the Task needs no other worker.
func TestAResultAfterAnUnconfirmedNoProgressStopIsKept(t *testing.T) {
	t.Parallel()

	eachNoProgress(t, func(t *testing.T, l noProgress) {
		w, d, c := l.quiet(t)
		w.loseLease()
		require.Equal(t, DispatchStopUnknown, w.dispatchOf(d.ID).Status)

		require.NoError(t, w.finish(c, success("done after all")))
		assert.Equal(t, DispatchSucceeded, w.dispatchOf(d.ID).Status)
		assert.Equal(t, TaskSucceeded, w.task(d.TaskID).Status)
		assert.Equal(t, "done after all", w.task(d.TaskID).Result)
	})
}

// Scenario (issue #2956): the owner cancels the Task while the stop is pending, or ends a stop that could not be
// confirmed. The Task ends canceled, by the owner, and gets no other worker.
func TestACancelDuringANoProgressStopCancelsTheTask(t *testing.T) {
	t.Parallel()

	eachNoProgress(t, func(t *testing.T, l noProgress) {
		w, d, c := l.quiet(t)
		w.cancel(d.TaskID, AddressOwner)
		assert.Equal(t, DispatchStopping, w.dispatchOf(d.ID).Status)
		assert.False(t, w.task(d.TaskID).Status.Terminal(), "the cancel waits for the stop")

		require.NoError(t, w.s.ReportStopped(t.Context(), w.again(c)))
		assert.Equal(t, TaskCanceled, w.task(d.TaskID).Status)
		assert.Equal(t, cause("owner", CancelTaskAsked), canceledEvent(t, w.s, d.TaskID))
		assert.Equal(t, l.summary, w.dispatchOf(d.ID).Result.Summary)
		w.waitsForTheStop(d)

		w, d, _ = l.quiet(t)
		w.loseLease()
		require.NoError(t, w.s.EndUnconfirmedStop(t.Context(), d.TaskID))
		assert.Equal(t, TaskCanceled, w.task(d.TaskID).Status)
		assert.Equal(t, cause("owner", CancelStopEnded), canceledEvent(t, w.s, d.TaskID))
		w.waitsForTheStop(d)
	})
}

// Scenario (issue #2956): a message to a worker that is being stopped for making no progress is refused, as one to a
// Task between two workers is: the next worker starts a new session and would not get it.
func TestAMessageDuringANoProgressStopIsRefused(t *testing.T) {
	t.Parallel()

	eachNoProgress(t, func(t *testing.T, l noProgress) {
		w, d, _ := l.quiet(t)

		for _, mode := range []MessageMode{MessageModeAuto, MessageModeRestart, MessageModeFollowUp} {
			_, err := w.s.SendTaskMessage(t.Context(), d.TaskID, SendMessageInput{
				SenderKind: SenderOwner, Body: "look at the logs", Mode: mode,
			})
			require.ErrorIs(t, err, ErrConflict, mode)
		}

		sent, err := w.s.ListTaskMessages(t.Context(), d.TaskID)
		require.NoError(t, err)
		assert.Empty(t, sent)
	})
}
