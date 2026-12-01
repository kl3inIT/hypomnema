package e2e

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// enqueueQuestion writes a question into the node's outbox, while its daemon is away, at the epoch the node holds.
func (w *world) enqueueQuestion(h statedb.Dispatch, reportID, text string) {
	w.t.Helper()

	db, err := statedb.Open(w.t.Context(), w.state, time.Now)
	require.NoError(w.t, err)

	defer func() { require.NoError(w.t, db.Close()) }()

	require.NoError(w.t, db.Enqueue(w.t.Context(), nodeproto.Report{
		ReportID: reportID, Kind: nodeproto.ReportQuestion, DispatchID: h.ID, Epoch: h.Epoch,
		Payload: mustMarshal(w.t, nodeproto.Ask{Text: text, To: "owner"}),
	}))
}

// Scenario: issue #1553, the review of PR #1539's probe. A stopped node's Dispatch is reaped to unknown at epoch 1;
// the node's hello queues the reattach, and the worker asks a valid question before the reattach is answered, so the
// question is queued at epoch 1 after it. The daemon sends both in that order. The reattach moves the Dispatch to
// epoch 2 and the node sends the question again at epoch 2: it is kept once, and its id reaches the ask by the
// report id the worker knows. Before the fix it was refused as stale, with no question kept.
//
// The window is one round trip, so the outbox is written as it stands then while the daemon is away, as
// TestAFinishQueuedBeforeAReattachsAnswerIsSavedAtTheNewEpoch does.
func TestAQuestionAskedWhileAReattachWaitsIsKeptAtTheNewEpoch(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	h, task := w.lapsed()
	w.queueReattach(h, "rep_reattach")
	w.enqueueQuestion(h, "rep_question", "deploy after the review?")

	r := newRefusals()
	w.startNode(r, w.token)

	var questionID string

	require.Eventually(t, func() bool {
		questionID = r.snapshot().asked["rep_question"]

		return questionID != ""
	}, wait, 5*time.Millisecond, "the question's id reaches the ask by the report id the worker knows")

	qs := w.questions(task.ID)
	require.Len(t, qs, 1, "the question is kept once")
	assert.Equal(t, questionID, qs[0].ID)
	assert.Equal(t, "deploy after the review?", qs[0].Text)
	assert.Equal(t, 2, w.dispatch(h.ID).Epoch)
	assert.Zero(t, r.count(), "the copy refused at epoch 1 does not end the ask")
}

// Scenario: issue #1553, a question is asked at most once. The control plane kept a question at epoch 1 while the
// Dispatch ran, and its answer was lost with the node; the lease then lapsed and the node's hello queued a reattach
// behind the question. The question keeps its report id, so the control plane's receipt answers the copy sent again
// with the question it kept; it is not moved to epoch 2 and asked a second time.
func TestAQuestionKeptBeforeTheLeaseLapsedIsNotAskedTwice(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	first := newFakeRunner()
	stop := w.startNode(first, w.token)
	task := w.task()
	worker := first.worker(t)
	require.NoError(t, worker.Started(t.Context(), "pid:42@1", "sess_1"))
	w.startRecorded(worker.ID())
	require.NoError(t, stop())

	d := w.dispatch(worker.ID())
	kept, err := w.svc.AskQuestion(t.Context(), orchestration.NodeCall{
		NodeID: d.NodeID, DispatchID: d.ID, Epoch: d.Epoch, RequestID: "rep_early",
	}, orchestration.Ask{Text: "deploy now?", To: orchestration.AddressOwner})
	require.NoError(t, err, "the control plane keeps the question; its answer never reaches the node")

	db := w.nodeDB()
	h, err := db.Get(t.Context(), d.ID)
	require.NoError(t, err)
	require.NoError(t, db.Close())
	w.enqueueQuestion(h, "rep_early", "deploy now?")

	reaped := w.leaseRunsOut()
	require.Equal(t, []string{d.ID}, reaped.Unknown)
	w.queueReattach(h, "rep_reattach")

	r := newRefusals()
	w.startNode(r, w.token)

	require.Eventually(t, func() bool { return w.dispatch(d.ID).Epoch == 2 }, wait, 5*time.Millisecond,
		"the reattach is answered")
	require.Eventually(t, func() bool { return r.snapshot().asked["rep_early"] == kept }, wait, 5*time.Millisecond,
		"the receipt answers the copy sent again with the question kept")

	qs := w.questions(task.ID)
	require.Len(t, qs, 1, "the question is asked once")
	assert.Equal(t, kept, qs[0].ID)
	assert.Zero(t, r.count())
}
