package orchestration

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// The scenarios of issue #2929, row 11: a cancel asked on a node that fell silent ends by itself after 17 minutes. The
// switch silent_handover is off but where a scenario turns it on, and the nodes state nothing, as older ones do. The
// same with the real daemon is in internal/e2e.

// notConfirmed is what the result of a cancel that ended without a confirmed stop says.
const notConfirmed = "stop not confirmed"

func (w *world) cancel(taskID string, by Addressee) {
	w.t.Helper()
	require.NoError(w.t, w.s.CancelTask(w.t.Context(), taskID, by))
}

func (w *world) one() (Task, Dispatch, NodeCall) {
	w.t.Helper()

	_, task := newRepoTask(w.t, w)
	d, c := w.start(task.ID)

	return task, d, c
}

// waits checks that the cancel of the Dispatch's Task is still pending.
func (w *world) waits(d Dispatch, status DispatchStatus) {
	w.t.Helper()
	require.Equal(w.t, status, w.dispatchOf(d.ID).Status)
	require.NotEqual(w.t, TaskCanceled, w.task(d.TaskID).Status)
}

// endedUnconfirmed checks that the Dispatch and its Task ended canceled, as asked first by who and why, with nothing
// counted against the Task.
func (w *world) endedUnconfirmed(d Dispatch, by Addressee, why string) {
	w.t.Helper()

	got := w.dispatchOf(d.ID)
	require.Equal(w.t, DispatchCanceled, got.Status)
	assert.Equal(w.t, FailureNone, got.FailureClass)
	require.NotNil(w.t, got.Result)
	assert.Contains(w.t, got.Result.Summary, notConfirmed)
	assert.Equal(w.t, CloseInterrupted, w.conversation(d.ConversationID).CloseReason)

	task := w.task(d.TaskID)
	assert.Equal(w.t, TaskCanceled, task.Status)
	assert.Zero(w.t, task.FailureCount)
	assert.Equal(w.t, cause(string(by), why), canceledEvent(w.t, w.s, d.TaskID))

	var attempts, silences int
	require.NoError(w.t, w.db.QueryRowContext(w.t.Context(),
		"SELECT attempts, node_silences FROM tasks WHERE id = ?", d.TaskID).Scan(&attempts, &silences))
	assert.Zero(w.t, attempts)
	assert.Zero(w.t, silences)
}

// Scenario: a node falls silent with a cancel pending, whichever way its Dispatch's outcome became unknown. The cancel
// ends 17 minutes after the node's last contact, not before; the first ask's actor and reason stay, though the owner
// asked again. The evidence of a push the worker made is refused from then on, and the node is told to release.
func TestACancelOnASilentNodeEndsAfter17Minutes(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name   string
		status DispatchStatus
		cause  UnknownCause
		// silent has the node fall silent with the cancel pending; the time it takes is part of the silence.
		silent func(w *world, d Dispatch, c NodeCall)
	}{
		{name: "unknown, the lease lost", status: DispatchUnknown, cause: UnknownLeaseLost,
			silent: func(w *world, d Dispatch, _ NodeCall) {
				w.loseLease()
				w.cancel(d.TaskID, AddressCoordinator)
			}},
		{name: "unknown, the exit unreported", status: DispatchUnknown, cause: UnknownExitedUnreported,
			silent: func(w *world, d Dispatch, c NodeCall) {
				require.NoError(w.t, w.s.ReportExited(w.t.Context(), w.again(c)))
				w.cancel(d.TaskID, AddressCoordinator)
			}},
		{name: "stop_unknown, the lease lost", status: DispatchStopUnknown, cause: UnknownLeaseLost,
			silent: func(w *world, d Dispatch, _ NodeCall) {
				w.cancel(d.TaskID, AddressCoordinator)
				w.loseLease()
			}},
		{name: "stop_unknown, the stop timed out", status: DispatchStopUnknown, cause: UnknownStopTimeout,
			silent: func(w *world, d Dispatch, c NodeCall) {
				w.cancel(d.TaskID, AddressCoordinator)
				require.True(w.t, w.heartbeat(c).StopRequested)
				w.advance(StopTimeout)
				w.reap()
			}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			task, d, c := w.one()
			w.heartbeat(c)
			since := w.clock.now
			report, head := w.lateHead(task.ID, c)

			tt.silent(w, d, c)
			require.Equal(t, tt.cause, w.dispatchOf(d.ID).UnknownCause)
			w.cancel(task.ID, AddressOwner)

			w.clock.now = since.Add(SilentHandoverAfter - time.Millisecond)
			w.reap()
			w.waits(d, tt.status)

			w.advance(time.Millisecond)
			w.reap()
			w.endedUnconfirmed(d, AddressCoordinator, CancelTaskAsked)

			require.ErrorIs(t, w.s.RecordPublishedHead(t.Context(), report, head), ErrConflict)
			assert.Empty(t, w.publishedHeads())
			assert.Equal(t, []Disposition{{DispatchID: d.ID, Kind: DispositionRelease}},
				w.connect([]string{d.ID}, Claim{DispatchID: d.ID, Epoch: c.Epoch}))
			assert.Empty(t, w.schedule().Created, "no other worker starts")
		})
	}
}

// Scenario: the cancel is asked once the node has been silent. The command itself ends it past the limit, and leaves it
// to the reaper before.
func TestACancelAskedOnANodeAlreadySilentEndsAtOnce(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	early, _ := w.start(w.tasks(specs(2)[0])[0].ID)
	late, _ := w.start(w.tasks(specs(2)[1])[0].ID)
	w.loseLease()

	w.advance(SilentHandoverAfter - LeaseDuration - time.Millisecond)
	w.cancel(early.TaskID, AddressOwner)
	w.waits(early, DispatchUnknown)

	w.advance(time.Millisecond)
	w.cancel(late.TaskID, AddressOwner)
	w.endedUnconfirmed(late, AddressOwner, CancelTaskAsked)

	w.reap()
	w.endedUnconfirmed(early, AddressOwner, CancelTaskAsked)
}

// Scenario: a whole Run is canceled. What ran on the silent node ends at its limit, or at once when it is past it, and
// each Task says that the Run was canceled.
func TestARunsCancelOnASilentNodeEndsEachTask(t *testing.T) {
	t.Parallel()

	for name, silence := range map[string]time.Duration{
		"before the limit": LeaseDuration,
		"past the limit":   SilentHandoverAfter,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			tasks := w.tasks(specs(3)...)
			first, _ := w.start(tasks[0].ID)
			second, _ := w.start(tasks[1].ID)
			w.loseLease()
			w.advance(silence - LeaseDuration)

			require.NoError(t, w.s.CancelRun(t.Context(), w.run.ID, AddressCoordinator))
			assert.Equal(t, TaskCanceled, w.task(tasks[2].ID).Status, "it never ran")

			if silence < SilentHandoverAfter {
				w.waits(first, DispatchUnknown)
				w.waits(second, DispatchUnknown)
				w.advance(SilentHandoverAfter - silence)
				w.reap()
			}

			w.endedUnconfirmed(first, AddressCoordinator, CancelRunCanceled)
			w.endedUnconfirmed(second, AddressCoordinator, CancelRunCanceled)
		})
	}
}

// Scenario: the control plane was down for 20 minutes, and the owner cancels before the first hello of a node that was
// well all along. The control plane's absence is no silence of the node: nothing ends before it has itself observed 17
// minutes. The node back before that gets the stop asked and confirms it.
func TestACancelAfterTheControlPlanesAbsenceWaitsForTheNode(t *testing.T) {
	t.Parallel()

	start := func(t *testing.T) (*world, Dispatch, NodeCall) {
		t.Helper()

		w := newWorld(t)
		_, d, c := w.one()
		w.advance(20 * time.Minute)
		w.s = New(w.db, w.clock, w.s.newID)
		w.reap()
		w.cancel(d.TaskID, AddressOwner)
		w.waits(d, DispatchUnknown)
		w.advance(SilentHandoverAfter - time.Millisecond)
		w.reap()
		w.waits(d, DispatchUnknown)

		return w, d, c
	}

	t.Run("the node is back", func(t *testing.T) {
		t.Parallel()

		w, d, c := start(t)
		require.Equal(t, []Disposition{{DispatchID: d.ID, Kind: DispositionReattach}},
			w.connect([]string{d.ID}, Claim{DispatchID: d.ID, Epoch: c.Epoch}))
		acc, err := w.s.ReattachDispatch(t.Context(), w.again(c), "pid:42@1")
		require.NoError(t, err)
		w.advance(time.Millisecond)
		w.reap()
		w.waits(d, DispatchStopping)

		c.Epoch = acc.Epoch
		require.NoError(t, w.s.ReportStopped(t.Context(), w.again(c)))
		assert.Equal(t, TaskCanceled, w.task(d.TaskID).Status)
		assert.Nil(t, w.dispatchOf(d.ID).Result, "this stop was confirmed")
	})

	t.Run("the node stays away", func(t *testing.T) {
		t.Parallel()

		w, d, _ := start(t)
		w.advance(time.Millisecond)
		w.reap()
		w.endedUnconfirmed(d, AddressOwner, CancelTaskAsked)
	})
}

// Scenario: the node is heard after the reaper found its silence: before the reaper has the writer, or once it has it
// and listed what is due. The silence is tested again before each settle: the cancel keeps its ordinary stop.
func TestANodeHeardBeforeTheCancelSettlesKeepsItsStop(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name           string
		onBegin, onRow bool
	}{
		{name: "before the reaper has the writer", onBegin: true},
		{name: "after the reaper listed what is due", onRow: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			_, d, _ := w.one()
			w.cancel(d.TaskID, AddressOwner)
			w.loseLease()

			var path string
			require.NoError(t, w.db.QueryRowContext(t.Context(),
				"SELECT file FROM pragma_database_list WHERE name = 'main'").Scan(&path))

			var s *Service
			heard := 0
			hear := func(now bool) {
				if now {
					heard++
					s.silent.hear(w.node.ID)
				}
			}
			db, err := sqlitetest.OpenObserved(t.Context(), sqlite.Config{Path: path},
				func(query string) { hear(tt.onRow && sqlitetest.IsQuery(query, "GetDispatch")) },
				sqlitetest.OnBegin(func() { hear(tt.onBegin) }))
			require.NoError(t, err)
			t.Cleanup(func() { _ = db.Close() })
			s = New(db, w.clock, w.s.newID)

			w.advance(SilentHandoverAfter)
			out, err := s.Reap(t.Context())
			require.NoError(t, err)
			require.Equal(t, 1, heard, "the reaper found the silence")
			assert.Empty(t, out.Canceled)
			w.waits(d, DispatchStopUnknown)
		})
	}
}

// Scenario: the owner cancels, and the node lets the worker go before it hears of the stop: its next hello leaves the
// Dispatch out. The Dispatch ends canceled, by who asked first. The evidence of a push it queued before is still taken.
func TestAHelloWithoutAStoppingDispatchUnderACancelEndsIt(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task, d, c := w.one()
	report, head := w.lateHead(task.ID, c)
	w.cancel(task.ID, AddressCoordinator)
	w.cancel(task.ID, AddressOwner)

	w.connect([]string{d.ID})
	w.waits(d, DispatchStopping)

	w.connect(nil)
	w.endedUnconfirmed(d, AddressCoordinator, CancelTaskAsked)

	require.NoError(t, w.s.RecordPublishedHead(t.Context(), report, head))
	assert.Equal(t, []PublishedHead{head}, w.publishedHeads())
}

// Scenario: the loop guard, not a cancel, asked for the stop. A hello that leaves the Dispatch out changes nothing.
func TestAHelloWithoutAStoppingDispatchNoCancelAskedForChangesNothing(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	d, _ := w.start(w.tasks(specs(1)...)[0].ID)
	w.tools(d, failing("make test", "no rule"), failing("make test", "no rule"), failing("make test", "no rule"))
	require.Equal(t, DispatchStopping, w.dispatchOf(d.ID).Status)

	w.connect(nil)
	w.waits(d, DispatchStopping)

	// Nor does the silence end it while no cancel is asked.
	w.loseLease()
	w.advance(time.Hour)
	w.reap()
	w.waits(d, DispatchStopUnknown)
}

// Scenario: with nothing else due, the reaper writes for the deadline alone, at the deadline and not before.
func TestTheCancelDeadlineAloneMakesReapWrite(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	_, d, _ := w.one()
	w.cancel(d.TaskID, AddressOwner)
	w.loseLease()
	s, log := w.observed()

	reap := func() int {
		log.reset()
		_, err := s.Reap(t.Context())
		require.NoError(t, err)

		return len(log.writes())
	}

	w.advance(SilentHandoverAfter - time.Millisecond)
	require.Zero(t, reap())
	w.advance(time.Millisecond)
	assert.Equal(t, 1, reap())
	w.endedUnconfirmed(d, AddressOwner, CancelTaskAsked)
	assert.Zero(t, reap())
	assert.Len(t, log.queries, 2, "an idle pass asks for the cancels in one statement beside its look at all timers")
}

// The reaper asks for the pending cancels at every pass, and each hello for those being stopped, beside years of
// history: both find their rows by an index.
func TestTheSilentCancelsReadsUseTheirIndexes(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openMigrated(t)

	for name, tt := range map[string]struct {
		read func(q *store.Queries) error
		uses string
	}{
		"ListUnknownUnderCancel": {read: func(q *store.Queries) error {
			_, err := q.ListUnknownUnderCancel(ctx)

			return err
		}, uses: "SEARCH d USING INDEX dispatches_status (status=?)"},
		"ListStoppingUnderCancelOfNode": {read: func(q *store.Queries) error {
			_, err := q.ListStoppingUnderCancelOfNode(ctx, "node_1")

			return err
		}, uses: "SEARCH d USING INDEX dispatches_node_stopping (node_id=?)"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			rec := &queryRecorder{DB: db}
			require.NoError(t, tt.read(store.New(rec)))
			plan := queryPlan(ctx, t, db, rec.query, rec.args...)
			t.Log(plan)
			assert.NotContains(t, plan, "SCAN", plan)
			assert.Contains(t, plan, tt.uses, plan)
			assert.Contains(t, plan, "SEARCH t USING INDEX sqlite_autoindex_tasks_1 (id=?)", plan)
		})
	}
}

// Scenario: with the switch on, a silent node's Dispatch that may be handed over has its Task canceled. The cancel
// wins, whichever came first, and no other worker starts.
func TestACancelWinsOverTheHandover(t *testing.T) {
	t.Parallel()

	armed := func(t *testing.T) (*silentWorld, Dispatch) {
		t.Helper()

		w := newSilentWorld(t)
		d, c := w.start(w.implement("a").ID)
		w.arm(&c)

		return w, d
	}
	nothingStarts := func(w *silentWorld) {
		w.t.Helper()
		w.pass(BackoffMax, w.other)
		assert.Empty(w.t, w.schedule().Created)
	}

	t.Run("asked before both are due", func(t *testing.T) {
		t.Parallel()

		w, d := armed(t)
		w.pass(SilentHandoverAfter-reapStep, w.other)
		w.cancel(d.TaskID, AddressOwner)
		w.waits(d, DispatchUnknown)
		require.Empty(t, w.pass(reapStep, w.other))
		w.endedUnconfirmed(d, AddressOwner, CancelTaskAsked)
		assert.Empty(t, w.notices(EscalationSilentHandover))
		nothingStarts(w)
	})

	t.Run("asked once both are due", func(t *testing.T) {
		t.Parallel()

		w, d := armed(t)
		w.pass(SilentHandoverAfter-reapStep, w.other)
		w.advance(reapStep)
		w.cancel(d.TaskID, AddressOwner)
		w.endedUnconfirmed(d, AddressOwner, CancelTaskAsked)
		require.Empty(t, w.pass(reapStep, w.other))
		assert.Empty(t, w.notices(EscalationSilentHandover))
		nothingStarts(w)
	})

	t.Run("asked after the hand-over", func(t *testing.T) {
		t.Parallel()

		w, d := armed(t)
		require.Equal(t, []string{d.ID}, w.pass(SilentHandoverAfter, w.other))
		w.cancel(d.TaskID, AddressOwner)
		assert.Equal(t, TaskCanceled, w.task(d.TaskID).Status)
		assert.Equal(t, DispatchFailed, w.dispatchOf(d.ID).Status, "it had ended before the cancel")
		nothingStarts(w)
	})

	t.Run("the hold does not count for a cancel", func(t *testing.T) {
		t.Parallel()

		w, d := armed(t)
		b, _ := w.startOn(w.other, w.implement("b").ID)
		w.cancel(d.TaskID, AddressOwner)
		w.pass(SilentHandoverAfter + LeaseDuration)
		w.endedUnconfirmed(d, AddressOwner, CancelTaskAsked)
		assert.Len(t, w.notices(EscalationSilentHold), 1)
		assert.Equal(t, DispatchUnknown, w.dispatchOf(b.ID).Status)
	})
}
