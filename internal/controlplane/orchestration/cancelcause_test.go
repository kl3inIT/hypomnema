package orchestration

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// canceledEvent is the payload of the Task's task.status event to canceled: who canceled it and why.
func canceledEvent(t *testing.T, s *Service, taskID string) map[string]any {
	t.Helper()

	page, err := s.ListEvents(t.Context(), 0, EventFilter{TaskID: taskID}, EventPageMax)
	require.NoError(t, err)

	var found []map[string]any

	for _, e := range page.Events {
		if e.Kind != EventTaskStatus {
			continue
		}

		var p map[string]any
		require.NoError(t, json.Unmarshal(e.Payload, &p))

		if p["to"] == string(TaskCanceled) {
			found = append(found, map[string]any{"canceled_by": p["canceled_by"], "reason": p["reason"]})
		}
	}

	require.Len(t, found, 1, "one canceled event for task %s", taskID)

	return found[0]
}

func cause(by, why string) map[string]any { return map[string]any{"canceled_by": by, "reason": why} }

// Scenario (issue #2782): a Task canceled before a worker took it says at once who canceled it.
func TestACancelWithoutAWorkerSaysWhoCanceledIt(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	tasks := w.tasks(NewTask{Ref: "a", Spec: "a"}, NewTask{Ref: "b", Spec: "b"})

	require.NoError(t, w.s.CancelTask(t.Context(), tasks[0].ID, AddressOwner))
	require.NoError(t, w.s.CancelTask(t.Context(), tasks[1].ID, AddressCoordinator))

	assert.Equal(t, cause("owner", CancelTaskAsked), canceledEvent(t, w.s, tasks[0].ID))
	assert.Equal(t, cause("coordinator", CancelTaskAsked), canceledEvent(t, w.s, tasks[1].ID))
}

// Scenario (issue #2782): a running worker is stopped first; the cancel that follows its confirmed stop still says
// who asked for it, whether the stop is confirmed, the worker exits, or the stop is late (stop_unknown).
func TestACancelOfARunningTaskKeepsItsCauseUntilTheStop(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	tasks := w.tasks(NewTask{Ref: "a", Spec: "a"}, NewTask{Ref: "b", Spec: "b"}, NewTask{Ref: "c", Spec: "c"})
	_, ca := w.start(tasks[0].ID)
	_, cb := w.start(tasks[1].ID)
	_, cc := w.start(tasks[2].ID)

	require.NoError(t, w.s.CancelTask(t.Context(), tasks[0].ID, AddressCoordinator))
	require.NoError(t, w.s.CancelTask(t.Context(), tasks[1].ID, AddressOwner))
	require.NoError(t, w.s.CancelTask(t.Context(), tasks[2].ID, AddressCoordinator))
	require.NoError(t, w.s.CancelTask(t.Context(), tasks[2].ID, AddressOwner), "a second ask keeps the first cause")

	require.NoError(t, w.s.ReportStopped(t.Context(), w.again(ca)))
	require.NoError(t, w.s.ReportExited(t.Context(), w.again(cb)))
	w.heartbeat(cc)
	w.advance(StopTimeout)
	w.reap()
	require.NoError(t, w.s.ReportStopped(t.Context(), w.again(cc)))

	assert.Equal(t, cause("coordinator", CancelTaskAsked), canceledEvent(t, w.s, tasks[0].ID))
	assert.Equal(t, cause("owner", CancelTaskAsked), canceledEvent(t, w.s, tasks[1].ID))
	assert.Equal(t, cause("coordinator", CancelTaskAsked), canceledEvent(t, w.s, tasks[2].ID))
}

// Scenario (issue #2782): canceling a Run cancels its Tasks, running or not, as run_canceled by who canceled it.
func TestARunsCancelSaysRunCanceledOnEachTask(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	tasks := w.tasks(NewTask{Ref: "a", Spec: "a"}, NewTask{Ref: "b", Spec: "b"})
	_, c := w.start(tasks[0].ID)

	require.NoError(t, w.s.CancelRun(t.Context(), w.run.ID, AddressCoordinator))
	require.NoError(t, w.s.ReportStopped(t.Context(), w.again(c)))

	for _, task := range tasks {
		assert.Equal(t, cause("coordinator", CancelRunCanceled), canceledEvent(t, w.s, task.ID))
	}
}

// Scenario (issue #2782): the control plane cancels the review of an older head when the head moves, and says so.
// A review the owner canceled before the head moved keeps the owner's cause
// (TestAHeadChangeWhileAnOwnerCanceledReviewStopsKeepsTheOwnersCancel).
func TestASupersededReviewSaysTheControlPlaneCanceledIt(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	w.author("narrow", "Fix it.")
	w.pr = green(firstHead, "")
	w.follow()
	require.Len(t, w.reviews(), 1)
	first := w.reviews()[0]

	w.advance(time.Minute)
	w.pr = green(secondHead, "")
	w.follow()
	require.Equal(t, TaskCanceled, w.task(first.ID).Status)

	assert.Equal(t, cause(CanceledByControlPlane, CancelReviewSuperseded), canceledEvent(t, w.s, first.ID))
}

func TestCauseOfStop(t *testing.T) {
	t.Parallel()

	for stop, want := range map[string]cancelCause{
		canceledBy(AddressOwner, CancelRunCanceled).stopReason(): {by: "owner", why: CancelRunCanceled},
		StopReasonSteeredRestart:                                 {by: CanceledByControlPlane, why: StopReasonSteeredRestart},
		"":                                                       {by: CanceledByControlPlane, why: CancelDispatchCanceled},
	} {
		assert.Equal(t, want, causeOfStop(stop), stop)
	}
}

// Scenario (issue #2782): the review of a pull request no worker made is superseded the same way when its head moves.
func TestASupersededOutsideReviewSaysTheControlPlaneCanceledIt(t *testing.T) {
	t.Parallel()

	w := roleWorld(t)
	ctx := t.Context()

	_, err := w.s.AddRepo(ctx, "hypomnema", "kl3inIT/hypomnema", "main", "", "", "", nil, nil)
	require.NoError(t, err)

	req := githost.Request{Repo: githost.Repo{Host: githost.GitHubHost, Path: "kl3inIT/hypomnema"}, Number: 2460}
	observe := func(head string) {
		require.NoError(t, w.s.ObserveGitHubReviewHead(ctx, req, ReviewHead{
			Branch: "docs/outside", SHA: head, Base: "main", Title: "Outside PR",
		}))
	}

	observe("aa11bb22cc33dd44ee55ff6677889900aabbccdd")
	first := w.schedule().Created
	require.Len(t, first, 1)
	d, err := w.s.GetDispatch(ctx, first[0]) // queued: a cancel of it is immediate
	require.NoError(t, err)

	w.advance(time.Minute)
	observe("bb22cc33dd44ee55ff6677889900aabbccddeeff")
	require.Equal(t, TaskCanceled, w.task(d.TaskID).Status)

	assert.Equal(t, cause(CanceledByControlPlane, CancelReviewSuperseded), canceledEvent(t, w.s, d.TaskID))
}
