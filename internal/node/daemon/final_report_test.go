package daemon

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Final reports around a reattach whose answer was lost (issue #3103), on the daemon and its state file.

var finalEnds = map[string]func(t *testing.T, w *Worker) error{
	nodeproto.ReportFinished: func(t *testing.T, w *Worker) error {
		return w.Finished(t.Context(), nodeproto.Finished{Summary: "done"})
	},
	nodeproto.ReportExited:  func(t *testing.T, w *Worker) error { return w.Exited(t.Context(), nodeproto.Exited{}) },
	nodeproto.ReportStopped: func(t *testing.T, w *Worker) error { return w.Stopped(t.Context(), nodeproto.Stopped{}) },
}

// answerAll is a control plane that holds dsp_1 at epoch: it takes what is sent on out in order, takes a reattach
// (which it answers with that same epoch when it took it before), and refuses a report of another epoch as stale. It
// returns what it committed and what it refused.
func answerAll(t *testing.T, d *Daemon, out chan nodeproto.Message, epoch int) (committed, refused []nodeproto.Report) {
	t.Helper()

	for len(out) > 0 {
		var r nodeproto.Report
		require.NoError(t, json.Unmarshal((<-out).Payload, &r))

		ack := nodeproto.ReportAck{ReportID: r.ReportID, Status: nodeproto.AckCommitted}

		switch {
		case r.Kind == nodeproto.ReportReattach:
			ack.Response = mustJSON(nodeproto.Accepted{Epoch: epoch})
			committed = append(committed, r)
		case r.Epoch != epoch:
			ack.Status, ack.Error = nodeproto.AckRejected, "stale epoch"
			refused = append(refused, r)
		default:
			committed = append(committed, r)
		}

		require.NoError(t, d.acked(t.Context(), ack))
	}

	return committed, refused
}

func finals(reports []nodeproto.Report) []nodeproto.Report {
	var out []nodeproto.Report

	for _, r := range reports {
		if r.Kind != nodeproto.ReportReattach && r.Kind != nodeproto.ReportStarted {
			out = append(out, r)
		}
	}

	return out
}

func requireSettled(t *testing.T, db *statedb.DB) {
	t.Helper()

	_, err := db.Get(t.Context(), "dsp_1")
	require.ErrorIs(t, err, statedb.ErrNotFound)

	pending, err := db.Pending(t.Context())
	require.NoError(t, err)
	assert.Empty(t, pending)
}

// Scenario: the outbox holds a final report and then a reattach, both at epoch 1. The control plane takes the reattach
// and its answer is lost with the connection. On the next connection the final report goes only after the answer, at
// epoch 2, once.
func TestAFinalReportWaitsBehindAReattachWhoseAnswerWasLost(t *testing.T) {
	t.Parallel()

	for kind, end := range finalEnds {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			db := openState(t)
			d := runningAtOne(t, db, newWithdrawRunner(), true)
			require.NoError(t, end(t, d.worker("dsp_1")))
			require.NoError(t, db.Enqueue(ctx, reattachAt(1)))

			_, err := d.openOut(ctx)
			require.NoError(t, err)
			d.closeOut()

			out, err := d.openOut(ctx)
			require.NoError(t, err)
			committed, refused := answerAll(t, d, out, 2)

			assert.Empty(t, refused)
			sent := finals(committed)
			require.Len(t, sent, 1)
			assert.Equal(t, kind, sent[0].Kind)
			assert.Equal(t, 2, sent[0].Epoch)
			requireSettled(t, db)
		})
	}
}

// Scenario: the start is not acknowledged either, so the worker's end waits behind it while the reattach goes (the
// order TestGeneratedOrdersOfRunTaskAndDispatchEvents found). The start's answer does not release the final report
// past the unanswered reattach.
func TestAFinalReportBehindAStartAndAReattachWaitsForBoth(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openState(t)
	d := runningAtOne(t, db, newWithdrawRunner(), true)
	require.NoError(t, db.Start(ctx, "shim:42", nodeproto.Report{
		ReportID: "rep_started2", Kind: nodeproto.ReportStarted, DispatchID: "dsp_1", Epoch: 1,
	}))
	require.NoError(t, finalEnds[nodeproto.ReportFinished](t, d.worker("dsp_1")))
	require.NoError(t, db.Enqueue(ctx, reattachAt(1)))

	out, err := d.openOut(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"rep_started2", "rep_reattach"}, idsAt(t, drain(t, out), 1))

	require.NoError(t, d.acked(ctx, nodeproto.ReportAck{ReportID: "rep_started2", Status: nodeproto.AckCommitted}))
	assert.Empty(t, drain(t, out), "the final report still waits for the reattach")

	require.NoError(t, d.acked(ctx, nodeproto.ReportAck{
		ReportID: "rep_reattach", Status: nodeproto.AckCommitted, Response: json.RawMessage(`{"epoch":2}`),
	}))
	committed, refused := answerAll(t, d, out, 2)
	assert.Empty(t, refused)
	require.Len(t, committed, 1)
	assert.Equal(t, 2, committed[0].Epoch)
	requireSettled(t, db)
}

// Scenario: the reattach is refused. The final report that waited goes at once, on the same connection, and whatever
// the control plane answers it, nothing is left in the outbox.
func TestARefusedReattachSendsTheFinalReportThatWaited(t *testing.T) {
	t.Parallel()

	for kind, end := range finalEnds {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			db := openState(t)
			d := runningAtOne(t, db, newWithdrawRunner(), true)
			require.NoError(t, db.Enqueue(ctx, reattachAt(1)))
			require.NoError(t, end(t, d.worker("dsp_1")))

			out, err := d.openOut(ctx)
			require.NoError(t, err)
			assert.Equal(t, []string{"rep_reattach"}, idsAt(t, drain(t, out), 1))

			require.NoError(t, d.acked(ctx, nodeproto.ReportAck{ReportID: "rep_reattach", Status: nodeproto.AckRejected}))
			sent := drain(t, out)
			require.Len(t, sent, 1)
			assert.Equal(t, kind, sent[0].Kind)
			assert.Equal(t, 1, sent[0].Epoch)

			require.NoError(t, d.acked(ctx, nodeproto.ReportAck{ReportID: sent[0].ReportID, Status: nodeproto.AckRejected}))
			requireSettled(t, db)
		})
	}
}

// Scenario (issue #1497): the worker ends after its reattach was queued, and the daemon restarts while both reports
// wait, before the reattach's answer was applied or after it was and before the reattach left the outbox. The final
// report goes once, at epoch 2. Silence past the node's limit keeps the ended Dispatch (issue #2929).
func TestAFinalReportAndItsReattachSurviveARestart(t *testing.T) {
	t.Parallel()

	for name, applied := range map[string]bool{"before the answer": false, "after the answer": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			db := openState(t)
			d := runningAtOne(t, db, newWithdrawRunner(), true)
			require.NoError(t, db.PermitRelease(ctx, "dsp_1", 1, true))
			require.NoError(t, db.Enqueue(ctx, reattachAt(1)))
			require.NoError(t, finalEnds[nodeproto.ReportFinished](t, d.worker("dsp_1")))

			if applied {
				_, err := db.Accept(ctx, "dsp_1", nodeproto.Accepted{Epoch: 2}, true)
				require.NoError(t, err)
			}

			next := daemonFor(db, newWithdrawRunner(), true)
			require.NoError(t, next.releasePermitted(ctx)) // its answeredAt is the zero time: the limit has passed
			_, err := db.Get(ctx, "dsp_1")
			require.NoError(t, err)

			out, err := next.openOut(ctx)
			require.NoError(t, err)
			committed, refused := answerAll(t, next, out, 2)
			assert.Empty(t, refused)
			require.Len(t, finals(committed), 1)
			assert.Equal(t, 2, finals(committed)[0].Epoch)
			requireSettled(t, db)
		})
	}
}

// Scenario (issue #1553, Q6): a control plane that did not say asks_across_epochs gets the earlier replay: the final
// report goes beside the reattach, at once, and is not held.
func TestAControlPlaneThatDoesNotAskAcrossEpochsGetsTheFinalReportAtOnce(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openState(t)
	d := runningAtOne(t, db, newWithdrawRunner(), false)
	require.NoError(t, db.Enqueue(ctx, reattachAt(1)))

	out, err := d.openOut(ctx)
	require.NoError(t, err)
	drain(t, out)

	require.NoError(t, finalEnds[nodeproto.ReportFinished](t, d.worker("dsp_1")))
	sent := drain(t, out)
	require.Len(t, sent, 1)
	assert.Equal(t, 1, sent[0].Epoch)
}
