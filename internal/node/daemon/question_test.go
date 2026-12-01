package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// askRunner records what the daemon tells the worker of its questions.
type askRunner struct {
	mu      sync.Mutex
	asked   map[string]string // report id → question id
	refused map[string]string // report id → reason
}

func (r *askRunner) Start(context.Context, statedb.Dispatch, Reporter) error { return nil }
func (r *askRunner) Adopt(context.Context, statedb.Dispatch, Reporter) error { return nil }
func (r *askRunner) Stop(string)                                             {}
func (r *askRunner) Release(string)                                          {}
func (r *askRunner) Answer(string, nodeproto.Question)                       {}
func (r *askRunner) ItemsAcked(nodeproto.ItemsAck)                           {}

func (r *askRunner) Asked(_, reportID, questionID string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.asked[reportID] = questionID
}

func (r *askRunner) Refused(_, reportID, reason string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.refused[reportID] = reason
}

func (r *askRunner) state() (asked, refused map[string]string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	asked, refused = map[string]string{}, map[string]string{}
	for k, v := range r.asked {
		asked[k] = v
	}

	for k, v := range r.refused {
		refused[k] = v
	}

	return asked, refused
}

// Scenario: issue #1518. A worker's question is sent, the connection is lost
// and the control plane cannot apply it for now: neither is an answer to the
// ask, and the question goes again after the reconnect, the same report. The
// control plane then refuses it for good, and that refusal, with its reason,
// is passed to the ask that waits for it, once; the report is settled and not
// sent again. A question it keeps is passed its id, never a refusal (Coder
// retries only a connection error or a 5xx, cli/ssh.go:76-120 at 6993824;
// Omnara settles a permanent rejection and fails the waiting call,
// client_socket.go:1322-1366 at 2ef7f95).
func TestOnlyARefusalForGoodFailsTheAsk(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, err := statedb.Open(ctx, filepath.Join(t.TempDir(), "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	runner := &askRunner{asked: map[string]string{}, refused: map[string]string{}}
	d := New(Config{}, db, runner, slog.New(slog.DiscardHandler))
	offer := nodeproto.Offer{DispatchID: "dsp_1", QuestionParts: true}
	accept := nodeproto.Report{ReportID: "rep_accept", Kind: nodeproto.ReportAccept, DispatchID: offer.DispatchID}
	added, err := db.AddOffer(ctx, offer, accept)
	require.NoError(t, err)
	require.True(t, added)
	require.NoError(t, db.Done(ctx, accept.ReportID))

	out, err := d.openOut(ctx)
	require.NoError(t, err)
	worker := d.worker(offer.DispatchID)
	require.NoError(t, worker.Started(ctx, "shim:42", "ses_1"))
	sent := func() []string {
		var ids []string
		for len(out) > 0 {
			var r nodeproto.Report
			require.NoError(t, json.Unmarshal((<-out).Payload, &r))
			ids = append(ids, r.ReportID)
		}

		return ids
	}
	started := sent()
	require.Len(t, started, 1)
	require.NoError(t, d.acked(ctx, nodeproto.ReportAck{ReportID: started[0], Status: nodeproto.AckCommitted}))

	long, err := worker.Ask(ctx, nodeproto.Ask{Text: "too long", To: "owner"})
	require.NoError(t, err)
	assert.Equal(t, []string{long}, sent())

	d.closeOut()
	out, err = d.openOut(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{long}, sent(), "a lost connection sends the question again")

	require.NoError(t, d.acked(ctx, nodeproto.ReportAck{
		ReportID: long, Status: nodeproto.AckTransient, Error: "database is locked",
	}))
	asked, refused := runner.state()
	assert.Empty(t, refused, "a failure that may pass is not an answer to the ask")
	assert.Empty(t, asked)

	d.closeOut()
	out, err = d.openOut(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{long}, sent(), "the question is still to send")

	reason := "invalid request: a question needs a text of at most 4000 characters"
	require.NoError(t, d.acked(ctx, nodeproto.ReportAck{ReportID: long, Status: nodeproto.AckRejected, Error: reason}))
	asked, refused = runner.state()
	assert.Equal(t, map[string]string{long: reason}, refused, "the ask learns the refusal and its reason")
	assert.Empty(t, asked)

	require.NoError(t, d.acked(ctx, nodeproto.ReportAck{ReportID: long, Status: nodeproto.AckRejected, Error: reason}))
	d.closeOut()
	out, err = d.openOut(ctx)
	require.NoError(t, err)
	assert.Empty(t, sent(), "a refused question is settled, not sent again")

	short, err := worker.Ask(ctx, nodeproto.Ask{Text: "short", To: "owner"})
	require.NoError(t, err)
	assert.Equal(t, []string{short}, sent())
	require.NoError(t, d.acked(ctx, nodeproto.ReportAck{
		ReportID: short, Status: nodeproto.AckCommitted, Response: json.RawMessage(`{"question_id":"q_1"}`),
	}))
	asked, refused = runner.state()
	assert.Equal(t, map[string]string{short: "q_1"}, asked)
	assert.Equal(t, map[string]string{long: reason}, refused, "a kept question is not refused")
}

// Scenario: issue #1553. A Dispatch's lease was lost at epoch 1 and the node reconnects: its reattach waits in the
// outbox. A question the worker asked before it (early) may have reached the control plane while the Dispatch ran
// at epoch 1, so it keeps its report id: the control plane's receipt answers a copy sent again, and a refusal reaches
// the ask, so it is never asked twice. Questions asked after the reattach was queued (late, later) carry epoch 1 but
// reach the control plane after it has marked the Dispatch unknown, so none can have been asked. When the reattach is
// answered at epoch 2 they move to it, in their order, under ids derived from theirs. The copies sent at epoch 1 are
// refused as stale, and those refusals find nothing to act on. The moved question's id is passed to the ask by the
// report id it was first sent with, the one its worker knows (Kafka's producer re-stamps with a new epoch only a batch
// never assigned a sequence, RecordAccumulator.java:1036-1048 at b019122dff; issue #1497's final report).
func TestAQuestionAskedWhileAReattachWaitsMovesToTheNewEpoch(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, err := statedb.Open(ctx, filepath.Join(t.TempDir(), "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	runner := &askRunner{asked: map[string]string{}, refused: map[string]string{}}
	d := New(Config{}, db, runner, slog.New(slog.DiscardHandler))
	offer := nodeproto.Offer{DispatchID: "dsp_1", QuestionParts: true}
	accept := nodeproto.Report{ReportID: "rep_accept", Kind: nodeproto.ReportAccept, DispatchID: offer.DispatchID}
	added, err := db.AddOffer(ctx, offer, accept)
	require.NoError(t, err)
	require.True(t, added)
	_, err = db.Accept(ctx, offer.DispatchID, nodeproto.Accepted{Epoch: 1})
	require.NoError(t, err)
	require.NoError(t, db.Done(ctx, accept.ReportID))

	out, err := d.openOut(ctx)
	require.NoError(t, err)
	type sentReport struct {
		id    string
		epoch int
	}
	sent := func() []sentReport {
		var got []sentReport
		for len(out) > 0 {
			var r nodeproto.Report
			require.NoError(t, json.Unmarshal((<-out).Payload, &r))
			got = append(got, sentReport{r.ReportID, r.Epoch})
		}

		return got
	}
	worker := d.worker(offer.DispatchID)
	require.NoError(t, worker.Started(ctx, "shim:42", "ses_1"))
	started := sent()
	require.Len(t, started, 1)
	require.NoError(t, d.acked(ctx, nodeproto.ReportAck{ReportID: started[0].id, Status: nodeproto.AckCommitted}))

	early, err := worker.Ask(ctx, nodeproto.Ask{Text: "asked before the lease was lost", To: "owner"})
	require.NoError(t, err)
	reattach := nodeproto.Report{
		ReportID: "rep_reattach", Kind: nodeproto.ReportReattach, DispatchID: offer.DispatchID, Epoch: 1,
		Payload: json.RawMessage(`{"process_ref":"shim:42"}`),
	}
	require.NoError(t, d.submit(ctx, reattach))
	late, err := worker.Ask(ctx, nodeproto.Ask{Text: "asked while the reattach waits", To: "owner"})
	require.NoError(t, err)
	later, err := worker.Ask(ctx, nodeproto.Ask{Text: "asked after it", To: "coordinator"})
	require.NoError(t, err)
	assert.Equal(t, []sentReport{{early, 1}, {reattach.ReportID, 1}, {late, 1}, {later, 1}}, sent())

	require.NoError(t, d.acked(ctx, nodeproto.ReportAck{
		ReportID: reattach.ReportID, Status: nodeproto.AckCommitted, Response: json.RawMessage(`{"epoch":2}`),
	}))
	moved := sent()
	require.Len(t, moved, 2, "the questions asked after the reattach go again at its epoch")
	assert.Equal(t, 2, moved[0].epoch)
	assert.Equal(t, 2, moved[1].epoch)
	assert.NotEqual(t, late, moved[0].id)
	assert.NotEqual(t, later, moved[1].id)

	pending, err := db.Pending(ctx)
	require.NoError(t, err)
	var queued []sentReport
	for _, r := range pending {
		queued = append(queued, sentReport{r.ReportID, r.Epoch})
	}
	assert.Equal(t, []sentReport{{early, 1}, moved[0], moved[1]}, queued,
		"the question asked before the reattach keeps its id and epoch; the moved ones keep their order")

	stale := "conflict: epoch 1 of dispatch dsp_1 is stale; the current one is 2"
	require.NoError(t, d.acked(ctx, nodeproto.ReportAck{ReportID: late, Status: nodeproto.AckRejected, Error: stale}))
	require.NoError(t, d.acked(ctx, nodeproto.ReportAck{ReportID: later, Status: nodeproto.AckRejected, Error: stale}))
	asked, refused := runner.state()
	assert.Empty(t, refused, "the refusal of a copy sent at epoch 1 does not end the ask")
	assert.Empty(t, asked)

	require.NoError(t, d.acked(ctx, nodeproto.ReportAck{
		ReportID: moved[0].id, Status: nodeproto.AckCommitted, Response: json.RawMessage(`{"question_id":"q_late"}`),
	}))
	notRunning := "conflict: dispatch dsp_1 is unknown, not running"
	require.NoError(t, d.acked(ctx, nodeproto.ReportAck{ReportID: early, Status: nodeproto.AckRejected,
		Error: notRunning}))
	require.NoError(t, d.acked(ctx, nodeproto.ReportAck{ReportID: moved[1].id, Status: nodeproto.AckRejected,
		Error: "conflict: dispatch dsp_1 already waits for an answer"}))
	asked, refused = runner.state()
	assert.Equal(t, map[string]string{late: "q_late"}, asked, "the ask learns the id by the report id it knows")
	assert.Equal(t, map[string]string{
		early: notRunning, later: "conflict: dispatch dsp_1 already waits for an answer",
	}, refused)

	d.closeOut()
	out, err = d.openOut(ctx)
	require.NoError(t, err)
	assert.Empty(t, sent(), "a question answered or refused is not sent again")
}
