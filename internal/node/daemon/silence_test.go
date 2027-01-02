package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// The scenarios of issue #2929, row 4: a node the control plane does not answer for SilenceLimit releases the workers
// it was permitted to, and only those. The daemon runs against a control plane that says only what the test tells it,
// on two clocks the test moves.

const silenceWait = 20 * time.Second

// twoClocks are the monotonic and the wall clock, moved apart or together.
type twoClocks struct {
	mu  sync.Mutex
	now instant
}

func (c *twoClocks) read() instant {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *twoClocks) advance(mono, wall time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = instant{mono: c.now.mono + mono, wall: c.now.wall.Add(wall)}
}

// silencePlane is the control plane's side of the connection. Its answers are the test's.
type silencePlane struct {
	t   *testing.T
	srv *httptest.Server

	mu     sync.Mutex
	hellos []nodeproto.HelloRequest
	// helloAt is how many reports had come before each hello.
	helloAt    []int
	reports    []nodeproto.Report
	heartbeats int
	conn       *websocket.Conn
	// disposition is the answer for each Dispatch claimed.
	disposition string
	// down refuses every connection; holdHello leaves a hello unanswered.
	down, holdHello bool
	// deaf leaves the node's heartbeats unanswered.
	deaf bool
	// reading runs as a report is read, before it counts as come; the connection's later messages wait for it.
	reading func(nodeproto.Report)
	// answer is the answer of a report; false: the answer is lost.
	answer func(nodeproto.Report) (nodeproto.ReportAck, bool)
}

func newSilencePlane(t *testing.T) *silencePlane {
	t.Helper()

	p := &silencePlane{t: t, disposition: nodeproto.DispositionRetain}
	p.answer = p.permitting(nodeproto.SilentReleasePermitted)

	mux := http.NewServeMux()
	mux.HandleFunc(nodeproto.PathHello, p.hello)
	mux.HandleFunc(nodeproto.PathSocket, p.socket)
	p.srv = httptest.NewServer(mux)
	t.Cleanup(p.srv.Close)

	return p
}

func (p *silencePlane) hello(w http.ResponseWriter, r *http.Request) {
	var req nodeproto.HelloRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		p.t.Error(err)
	}

	p.mu.Lock()
	down, hold := p.down, p.holdHello
	if !down {
		p.hellos = append(p.hellos, req)
		p.helloAt = append(p.helloAt, len(p.reports))
	}
	resp := nodeproto.HelloResponse{NodeID: "nod_1", HeartbeatAfterMs: time.Hour.Milliseconds()}
	for _, c := range req.Claims {
		resp.Dispositions = append(resp.Dispositions, nodeproto.Disposition{DispatchID: c.DispatchID, Kind: p.disposition})
	}
	p.mu.Unlock()

	switch {
	case down:
		http.Error(w, "down", http.StatusServiceUnavailable)
	case hold:
		<-r.Context().Done()
	default:
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			p.t.Error(err)
		}
	}
}

func (p *silencePlane) socket(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	down := p.down
	p.mu.Unlock()

	if down {
		http.Error(w, "down", http.StatusServiceUnavailable)

		return
	}

	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()

	p.mu.Lock()
	p.conn = conn
	p.mu.Unlock()

	for {
		var msg nodeproto.Message
		if wsjson.Read(r.Context(), conn, &msg) != nil {
			return
		}

		p.took(conn, msg) //nolint:contextcheck // an answer outlives the request, as the test sends some later
	}
}

func (p *silencePlane) took(conn *websocket.Conn, msg nodeproto.Message) {
	if msg.Type == nodeproto.TypeHeartbeat {
		p.mu.Lock()
		p.heartbeats++
		deaf := p.deaf
		p.mu.Unlock()

		if !deaf {
			p.send(conn, nodeproto.TypeHeartbeatAck, nodeproto.HeartbeatAck{})
		}
	}

	if msg.Type == nodeproto.TypeReport {
		var report nodeproto.Report
		if err := json.Unmarshal(msg.Payload, &report); err != nil {
			p.t.Error(err)
		}

		p.mu.Lock()
		reading := p.reading
		p.mu.Unlock()

		if reading != nil {
			reading(report)
		}

		p.mu.Lock()
		p.reports = append(p.reports, report)
		answer := p.answer
		p.mu.Unlock()

		if ack, ok := answer(report); ok {
			ack.ReportID = report.ReportID
			p.send(conn, nodeproto.TypeReportAck, ack)
		}
	}
}

// send writes to the node; a connection the node has left takes nothing.
func (p *silencePlane) send(conn *websocket.Conn, kind nodeproto.Type, payload any) {
	msg, err := nodeproto.Encode(kind, payload)
	if err != nil {
		p.t.Error(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), silenceWait)
	defer cancel()

	_ = wsjson.Write(ctx, conn, msg)
}

// say sends one message on the connection the node holds now.
func (p *silencePlane) say(kind nodeproto.Type, payload any) {
	p.mu.Lock()
	conn := p.conn
	p.mu.Unlock()

	p.send(conn, kind, payload)
}

func (p *silencePlane) set(change func()) {
	p.mu.Lock()
	defer p.mu.Unlock()

	change()
}

// hangUp ends the connection the node holds now.
func (p *silencePlane) hangUp() {
	p.mu.Lock()
	conn := p.conn
	p.mu.Unlock()

	_ = conn.CloseNow()
}

// silent leaves everything the node says unanswered from now on.
func (p *silencePlane) silent() {
	p.set(func() {
		p.deaf = true
		p.answer = func(nodeproto.Report) (nodeproto.ReportAck, bool) { return nodeproto.ReportAck{}, false }
	})
}

func committed(response any) (nodeproto.ReportAck, bool) {
	return nodeproto.ReportAck{Status: nodeproto.AckCommitted, Response: mustJSON(response)}, true
}

// permitting commits every report, and gives the lease beats of the Dispatches named, or of all, said.
func (p *silencePlane) permitting(said string, ids ...string) func(nodeproto.Report) (nodeproto.ReportAck, bool) {
	return func(r nodeproto.Report) (nodeproto.ReportAck, bool) {
		switch {
		case r.Kind == nodeproto.ReportAccept || r.Kind == nodeproto.ReportReattach:
			return committed(nodeproto.Accepted{Epoch: r.Epoch + 1})
		case r.Kind == nodeproto.ReportHeartbeat && (len(ids) == 0 || slices.Contains(ids, r.DispatchID)):
			return committed(nodeproto.Beat{SilentRelease: said})
		default:
			return committed(nodeproto.Beat{})
		}
	}
}

func (p *silencePlane) reportsSince(from int, kind string) []nodeproto.Report {
	p.mu.Lock()
	defer p.mu.Unlock()

	var out []nodeproto.Report
	for _, r := range p.reports[from:] {
		if r.Kind == kind {
			out = append(out, r)
		}
	}

	return out
}

func (p *silencePlane) count() (hellos, heartbeats, reports int) {
	p.mu.Lock()
	defer p.mu.Unlock()

	return len(p.hellos), p.heartbeats, len(p.reports)
}

// saysKept waits for a lease beat of id sent from now on that states whether the node keeps its permission as kept.
func (p *silencePlane) saysKept(id string, kept bool) {
	p.t.Helper()

	_, _, from := p.count()
	require.Eventually(p.t, func() bool {
		for _, r := range p.reportsSince(from, nodeproto.ReportHeartbeat) {
			var beat nodeproto.DispatchHeartbeat
			if len(r.Payload) > 0 && json.Unmarshal(r.Payload, &beat) != nil {
				return false
			}
			if r.DispatchID == id && beat.ReleasePermitted == kept {
				return true
			}
		}

		return false
	}, silenceWait, time.Millisecond, "a lease beat of %s stating kept=%v", id, kept)
}

// nextHello waits for the hello after the first n and returns it with how many reports had come before it.
func (p *silencePlane) nextHello(n int) (nodeproto.HelloRequest, int) {
	p.t.Helper()

	require.Eventually(p.t, func() bool { hellos, _, _ := p.count(); return hellos > n },
		silenceWait, time.Millisecond, "a hello after %d", n)

	p.mu.Lock()
	defer p.mu.Unlock()

	return p.hellos[n], p.helloAt[n]
}

// silenceRunner records which workers the daemon adopts, releases and stops.
type silenceRunner struct {
	callRunner

	startErr error
	// releasing runs while a worker is released.
	releasing func(id string)
	// adoption is the context of the last adoption.
	adoption context.Context //nolint:containedctx // the test asks whether it was canceled
}

func (r *silenceRunner) Start(ctx context.Context, d statedb.Dispatch, w Reporter) error {
	return errors.Join(r.callRunner.Start(ctx, d, w), r.startErr)
}

func (r *silenceRunner) Adopt(ctx context.Context, d statedb.Dispatch, _ Reporter) error {
	r.mu.Lock()
	r.adoption = ctx
	r.mu.Unlock()
	r.note("adopt " + d.ID)

	return nil
}
func (r *silenceRunner) Stop(id string)                            { r.note("stop " + id) }
func (r *silenceRunner) Answer(id string, _ nodeproto.Question)    { r.note("answer " + id) }
func (r *silenceRunner) Steer(id string, _ nodeproto.SteerMessage) { r.note("steer " + id) }
func (r *silenceRunner) Release(id string) {
	if r.releasing != nil {
		r.releasing(id)
	}
	r.note("release " + id)
}

func (r *silenceRunner) released() []string {
	var out []string
	for _, call := range r.seen() {
		if id, ok := strings.CutPrefix(call, "release "); ok {
			out = append(out, id)
		}
	}
	slices.Sort(out)

	return out
}

// silencePhone has the daemon send a heartbeat when the test asks.
type silencePhone struct{ changed chan struct{} }

func (silencePhone) Status() nodeproto.DeviceState { return nodeproto.DeviceState{} }
func (silencePhone) Ask(context.Context, bool)     {}
func (p silencePhone) Changed() <-chan struct{}    { return p.changed }
func (silencePhone) Call(context.Context, string, string, json.RawMessage) nodeproto.DeviceAnswer {
	return nodeproto.DeviceAnswer{}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *syncBuffer) lines(event string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()

	var out []string
	for line := range strings.Lines(b.buf.String()) {
		if strings.Contains(line, event) {
			out = append(out, line)
		}
	}

	return out
}

type silentNode struct {
	t      *testing.T
	plane  *silencePlane
	db     *statedb.DB
	clock  *twoClocks
	runner *silenceRunner
	// workers, when set, runs the workers in place of runner.
	workers Runner
	phone   silencePhone
	ticks   chan time.Time
	logs    *syncBuffer
	d       *Daemon
	stop    func()
}

func newSilentNode(t *testing.T, held ...string) *silentNode {
	t.Helper()

	n := &silentNode{
		t: t, plane: newSilencePlane(t), db: openState(t),
		clock: &twoClocks{now: instant{wall: time.Date(2026, 12, 25, 8, 0, 0, 0, time.UTC)}},
	}
	for _, id := range held {
		accept := nodeproto.Report{ReportID: "rep_accept_" + id, Kind: nodeproto.ReportAccept, DispatchID: id}
		_, err := n.db.AddOffer(t.Context(), nodeproto.Offer{DispatchID: id}, accept)
		require.NoError(t, err)
		_, err = n.db.Accept(t.Context(), id, nodeproto.Accepted{Epoch: 1}, false)
		require.NoError(t, err)
		require.NoError(t, n.db.Done(t.Context(), accept.ReportID))
	}

	return n
}

// run starts a daemon over the node's state, as the node's service does after a restart too.
func (n *silentNode) run() {
	n.t.Helper()
	n.prepare()
	n.start()
}

func (n *silentNode) prepare() {
	n.t.Helper()

	n.runner = &silenceRunner{callRunner: callRunner{starting: make(chan struct{})}}
	n.phone = silencePhone{changed: make(chan struct{})}
	n.ticks, n.logs = make(chan time.Time), &syncBuffer{}
	workers := n.workers
	if workers == nil {
		workers = n.runner
	}
	n.d = New(Config{URL: n.plane.srv.URL, Token: "t", LeaseEvery: 5 * time.Millisecond, Phone: n.phone},
		n.db, workers, slog.New(slog.NewTextHandler(n.logs, nil)))
	n.d.clock = n.clock.read
	ticks := n.ticks
	n.d.silenceTicks = func() (<-chan time.Time, func()) { return ticks, func() {} }
}

func (n *silentNode) start() {
	n.t.Helper()

	ctx, cancel := context.WithCancel(n.t.Context())
	done := make(chan error, 1)
	go func() { done <- n.d.Run(ctx) }()
	n.stop = sync.OnceFunc(func() {
		cancel()
		assert.NoError(n.t, <-done)
	})
	n.t.Cleanup(n.stop)
}

// passes moves both clocks on and returns once the node measured its silence there and went on: a second tick is
// taken only once the first was acted on.
func (n *silentNode) passes(d time.Duration) {
	n.t.Helper()
	n.jumps(d, d)
	n.tick()
}

func (n *silentNode) jumps(mono, wall time.Duration) {
	n.t.Helper()
	n.clock.advance(mono, wall)
	n.tick()
}

func (n *silentNode) tick() {
	n.t.Helper()

	select {
	case n.ticks <- time.Time{}:
	case <-time.After(silenceWait):
		n.t.Fatal("the node does not measure its silence")
	}
}

func (n *silentNode) releases(ids ...string) {
	n.t.Helper()

	require.Eventually(n.t, func() bool { return slices.Equal(n.runner.released(), ids) }, silenceWait, time.Millisecond,
		"released: %v", ids)
}

// beats has the node send one heartbeat, and returns once the control plane has it.
func (n *silentNode) beats() {
	n.t.Helper()

	_, before, _ := n.plane.count()
	n.phone.changed <- struct{}{}
	require.Eventually(n.t, func() bool { _, now, _ := n.plane.count(); return now > before }, silenceWait,
		time.Millisecond)
}

// Scenario: a route cut one way. The control plane hears the node, whose heartbeats at minute 10 go unanswered. The
// count runs from the last heartbeat that was answered: at 14:59 nothing is released, at 15:00 the permitted worker
// is, and the one with no permission is not. The next the control plane hears is a hello with what is still held.
func TestAPermittedWorkerIsReleasedAtTheLimit(t *testing.T) {
	t.Parallel()

	n := newSilentNode(t, "dsp_free", "dsp_pinned")
	n.plane.set(func() { n.plane.answer = n.plane.permitting(nodeproto.SilentReleasePermitted, "dsp_free") })
	n.run()
	n.plane.saysKept("dsp_free", true)
	n.plane.saysKept("dsp_pinned", false)

	n.plane.silent()
	n.passes(10 * time.Minute)
	n.beats()
	n.passes(4*time.Minute + 59*time.Second)
	assert.Empty(t, n.runner.released(), "at 14:59")
	hellos, _, _ := n.plane.count()

	n.jumps(time.Second, time.Second)
	n.releases("dsp_free")

	hello, _ := n.plane.nextHello(hellos)
	assert.Equal(t, []string{"dsp_pinned"}, hello.Held)
	assert.Equal(t, []nodeproto.Claim{{DispatchID: "dsp_pinned", Epoch: 1}}, hello.Claims)
	assert.NotContains(t, n.runner.seen(), "stop dsp_free", "a release is no stop")

	lines := n.logs.lines("node.silence_released")
	require.Len(t, lines, 1)
	assert.Contains(t, lines[0], "dsp_free")
	assert.NotContains(t, lines[0], "dsp_pinned")
	assert.Contains(t, lines[0], "silence=15m0s")
}

// Scenario: the answer to a heartbeat sent at minute 10 arrives at minute 14. The count runs from minute 10, when it
// was sent: the worker is released at 25:00, not at 24:59 nor at 29:00.
func TestSilenceCountsFromWhenTheAnsweredHeartbeatWasSent(t *testing.T) {
	t.Parallel()

	n := newSilentNode(t, "dsp_1")
	n.run()
	n.plane.saysKept("dsp_1", true)

	n.plane.silent()
	n.passes(10 * time.Minute)
	n.beats()
	n.passes(4 * time.Minute)
	n.plane.say(nodeproto.TypeHeartbeatAck, nodeproto.HeartbeatAck{})
	// Messages are handled in order: the stop is seen once the answer was taken.
	n.plane.say(nodeproto.TypeStop, nodeproto.Stop{DispatchID: "dsp_other"})
	require.Eventually(t, func() bool { return slices.Contains(n.runner.seen(), "stop dsp_other") }, silenceWait,
		time.Millisecond)

	n.passes(10*time.Minute + 59*time.Second)
	assert.Empty(t, n.runner.released(), "14:59 after the send")

	n.jumps(time.Second, time.Second)
	n.releases("dsp_1")
}

// Scenario: the machine slept, which only the wall clock shows, or its wall clock was set back while the control plane
// was silent. Whichever clock shows more counts.
func TestSilenceIsTheLongerOfTheTwoClocks(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		mono, wall time.Duration
	}{
		{name: "the machine slept 20 minutes", wall: 20 * time.Minute},
		{name: "the wall clock was set back an hour", mono: 15 * time.Minute, wall: -time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			n := newSilentNode(t, "dsp_1")
			n.run()
			n.plane.saysKept("dsp_1", true)
			n.plane.silent()

			n.jumps(tc.mono, tc.wall)
			n.releases("dsp_1")
		})
	}
}

// Scenario: the node wakes after 40 minutes on a connection that still stands, and an answer comes before it measured
// its silence. The limit had passed: the worker is released all the same.
func TestAnAnswerAfterTheLimitDoesNotUndoIt(t *testing.T) {
	t.Parallel()

	n := newSilentNode(t, "dsp_1")
	n.run()
	n.plane.saysKept("dsp_1", true)
	n.plane.silent()

	n.clock.advance(0, 40*time.Minute)
	n.beats()
	n.plane.say(nodeproto.TypeHeartbeatAck, nodeproto.HeartbeatAck{})
	n.releases("dsp_1")
}

// Scenario: the control plane is down. The node keeps the last instruction it heard while it cannot connect.
func TestADisconnectedNodeKeepsItsLastInstruction(t *testing.T) {
	t.Parallel()

	n := newSilentNode(t, "dsp_1")
	n.run()
	n.plane.saysKept("dsp_1", true)
	n.plane.set(func() { n.plane.down = true })
	n.plane.hangUp()

	n.passes(14*time.Minute + 59*time.Second)
	assert.Empty(t, n.runner.released())
	hellos, _, _ := n.plane.count()

	n.jumps(time.Second, time.Second)
	n.releases("dsp_1")

	n.plane.set(func() { n.plane.down = false })
	hello, _ := n.plane.nextHello(hellos)
	assert.Empty(t, hello.Held)
	assert.True(t, hello.ListsHeld)
}

// Scenario: the connection a worker was adopted on ends. The worker was not canceled by that: the runner asks its
// adoption's context whether a release or a shutdown did, and would then spare the scope of a worker that ended.
func TestAnAdoptionOutlivesItsConnection(t *testing.T) {
	t.Parallel()

	n := newSilentNode(t, "dsp_1")
	n.run()
	n.beats()
	n.plane.hangUp()
	n.plane.nextHello(1)

	n.runner.mu.Lock()
	defer n.runner.mu.Unlock()
	assert.NoError(t, n.runner.adoption.Err())
}

// Scenario: nothing permits a release for 20 minutes of silence: a control plane of an earlier release, whose answers
// have no such field; a permission whose answer was lost; one in a beat the control plane refused; a value this node
// does not know.
func TestWithoutAPermissionNothingIsReleased(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		answer func(nodeproto.Report) (nodeproto.ReportAck, bool)
	}{
		{name: "an earlier control plane", answer: func(nodeproto.Report) (nodeproto.ReportAck, bool) {
			return nodeproto.ReportAck{
				Status:   nodeproto.AckCommitted,
				Response: json.RawMessage(`{"lease_expires_at":"2026-12-25T08:01:30Z","stop_requested":false,"answers":[]}`),
			}, true
		}},
		{name: "a lost answer", answer: func(nodeproto.Report) (nodeproto.ReportAck, bool) {
			return nodeproto.ReportAck{}, false
		}},
		{name: "a refused beat", answer: func(nodeproto.Report) (nodeproto.ReportAck, bool) {
			return nodeproto.ReportAck{
				Status:   nodeproto.AckRejected,
				Response: mustJSON(nodeproto.Beat{SilentRelease: nodeproto.SilentReleasePermitted}),
			}, true
		}},
		{name: "an unknown value", answer: func(nodeproto.Report) (nodeproto.ReportAck, bool) {
			return committed(nodeproto.Beat{SilentRelease: "a value of a later release"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			n := newSilentNode(t, "dsp_1")
			n.plane.set(func() { n.plane.answer = tc.answer })
			n.run()
			for range 3 {
				n.plane.saysKept("dsp_1", false)
			}
			for _, r := range n.plane.reportsSince(0, nodeproto.ReportHeartbeat) {
				assert.Empty(t, r.Payload, "a beat with nothing to state is an earlier node's")
			}

			n.plane.silent()
			n.passes(20 * time.Minute)
			assert.Empty(t, n.runner.released())
			assert.Empty(t, n.logs.lines("node.silence_released"))
		})
	}
}

// Scenario: an answer changes only what the node keeps for the epoch it holds. The answer to a beat of epoch 1 that
// comes once the node holds epoch 2 neither gives a permission nor takes one, and a reattach keeps none of epoch 1.
func TestAnAnswerForAnotherEpochChangesNothing(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	n := newSilentNode(t, "dsp_1")
	d := New(Config{}, n.db, &silenceRunner{}, slog.New(slog.DiscardHandler))
	kept := func() bool {
		t.Helper()
		h, err := n.db.Get(ctx, "dsp_1")
		require.NoError(t, err)

		return h.ReleasePermitted
	}
	beat := func(id string, epoch int) {
		d.newID = func(string) string { return id }
		d.ephemeralReport(nodeproto.Report{Kind: nodeproto.ReportHeartbeat, DispatchID: "dsp_1", Epoch: epoch})
	}
	answer := func(id, said string) {
		t.Helper()
		ack, _ := committed(nodeproto.Beat{SilentRelease: said})
		ack.ReportID = id
		require.NoError(t, d.acked(ctx, ack))
	}

	beat("rep_a", 1)
	beat("rep_b", 1)
	beat("rep_c", 1)
	answer("rep_a", nodeproto.SilentReleasePermitted)
	assert.True(t, kept())

	_, err := n.db.Accept(ctx, "dsp_1", nodeproto.Accepted{Epoch: 2}, false)
	require.NoError(t, err)
	assert.False(t, kept(), "the permission was for epoch 1")
	answer("rep_b", nodeproto.SilentReleasePermitted)
	assert.False(t, kept())

	beat("rep_d", 2)
	answer("rep_d", nodeproto.SilentReleasePermitted)
	answer("rep_c", nodeproto.SilentReleaseOff)
	assert.True(t, kept())
}

// Scenario: a refused beat takes no permission away: the node says hello again and still states it.
func TestARefusedBeatKeepsThePermission(t *testing.T) {
	t.Parallel()

	n := newSilentNode(t, "dsp_1")
	n.run()
	n.plane.saysKept("dsp_1", true)

	hellos, _, _ := n.plane.count()
	n.plane.set(func() {
		n.plane.answer = func(nodeproto.Report) (nodeproto.ReportAck, bool) {
			return nodeproto.ReportAck{Status: nodeproto.AckRejected}, true
		}
	})
	n.plane.nextHello(hellos)
	n.plane.saysKept("dsp_1", true)
}

// Scenario: the control plane's switch goes off. One answer that says so disarms every Dispatch the node holds; an
// answer without a permission withdraws its own Dispatch's only.
func TestAPermissionIsWithdrawn(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, said string
		releases   []string
	}{
		{name: "the switch is off", said: nodeproto.SilentReleaseOff},
		{name: "one Dispatch's is gone", said: "", releases: []string{"dsp_b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			n := newSilentNode(t, "dsp_a", "dsp_b")
			n.run()
			n.plane.saysKept("dsp_a", true)
			n.plane.saysKept("dsp_b", true)

			n.plane.set(func() {
				n.plane.answer = func(r nodeproto.Report) (nodeproto.ReportAck, bool) {
					ack, _ := committed(nodeproto.Beat{SilentRelease: tc.said})

					return ack, r.DispatchID == "dsp_a"
				}
			})
			n.plane.saysKept("dsp_a", false)
			n.plane.saysKept("dsp_b", tc.releases != nil)

			n.plane.silent()
			n.jumps(20*time.Minute, 20*time.Minute)
			if tc.releases == nil {
				n.tick()
			}
			n.releases(tc.releases...)
		})
	}
}

// Scenario: the node returns at 14:59 and is told to reattach; the control plane commits the reattach and its answer
// is lost. At 15:00 the worker is released, whatever was accepted: the next hello leaves it out, which ends its
// Dispatch, and the queued reattach is not sent again.
func TestAReattachWhoseAnswerWasLostIsReleased(t *testing.T) {
	t.Parallel()

	n := newSilentNode(t, "dsp_1")
	n.run()
	n.plane.saysKept("dsp_1", true)
	n.plane.set(func() { n.plane.down = true })
	n.plane.hangUp()
	n.passes(14*time.Minute + 59*time.Second)

	hellos, _, _ := n.plane.count()
	n.plane.silent()
	n.plane.set(func() { n.plane.down, n.plane.disposition = false, nodeproto.DispositionReattach })
	n.plane.nextHello(hellos)
	require.Eventually(t, func() bool { return len(n.plane.reportsSince(0, nodeproto.ReportReattach)) == 1 },
		silenceWait, time.Millisecond)
	assert.Empty(t, n.runner.released())

	n.jumps(time.Second, time.Second)
	n.releases("dsp_1")
	hello, at := n.plane.nextHello(hellos + 1)
	assert.Empty(t, hello.Held)
	n.beats()
	assert.Empty(t, n.plane.reportsSince(at, nodeproto.ReportReattach))
}

// Scenario: a hello is on its way when the limit passes. Its answer is not waited for: the worker is released and the
// node says another hello, without it.
func TestAHelloUnderWayDoesNotHoldTheRelease(t *testing.T) {
	t.Parallel()

	n := newSilentNode(t, "dsp_1")
	n.run()
	n.plane.saysKept("dsp_1", true)
	hellos, _, _ := n.plane.count()
	n.plane.set(func() { n.plane.holdHello = true })
	n.plane.hangUp()
	claimed, _ := n.plane.nextHello(hellos)
	assert.Equal(t, []string{"dsp_1"}, claimed.Held)

	n.plane.set(func() { n.plane.holdHello = false })
	n.jumps(15*time.Minute, 15*time.Minute)
	n.releases("dsp_1")
	hello, _ := n.plane.nextHello(hellos + 1)
	assert.Empty(t, hello.Held)
}

// Scenario: a worker finished while the control plane was silent. Its final report, queued at the limit, still settles
// its Dispatch: the hello lists it as held, and the report goes after it. The outbox sends it until it is answered, so
// the control plane may read it more than once, under the one report id it takes once.
func TestAFinalReportQueuedAtTheLimitStillSettles(t *testing.T) {
	t.Parallel()

	n := newSilentNode(t, "dsp_done", "dsp_runs")
	n.run()
	n.plane.saysKept("dsp_done", true)
	n.plane.saysKept("dsp_runs", true)
	n.plane.silent()

	// The first send is read only after the next hello, as a loaded machine may order two connections.
	held, late := make(chan struct{}), make(chan struct{})
	readLate := sync.OnceFunc(func() { close(late) })
	t.Cleanup(readLate)
	var first sync.Once
	n.plane.set(func() {
		n.plane.reading = func(r nodeproto.Report) {
			if r.Kind != nodeproto.ReportFinished {
				return
			}

			isFirst := false
			first.Do(func() { isFirst = true })
			if isFirst {
				close(held)
				<-late
			}
		}
	})
	require.NoError(t, n.d.worker("dsp_done").Finished(t.Context(), nodeproto.Finished{Summary: "done"}))
	select {
	case <-held:
	case <-time.After(silenceWait):
		t.Fatal("the final report is not sent")
	}
	queued, err := n.db.Pending(t.Context())
	require.NoError(t, err)
	require.Len(t, queued, 1, "one final report is queued")
	n.passes(14 * time.Minute)

	hellos, _, _ := n.plane.count()
	n.plane.set(func() { n.plane.answer = n.plane.permitting("") })
	n.jumps(time.Minute, time.Minute)
	n.releases("dsp_runs")

	hello, _ := n.plane.nextHello(hellos)
	assert.Equal(t, []string{"dsp_done"}, hello.Held)
	assert.Empty(t, hello.Claims)
	require.Eventually(t, func() bool {
		_, err := n.db.Get(t.Context(), "dsp_done")

		return errors.Is(err, statedb.ErrNotFound)
	}, silenceWait, time.Millisecond, "the report is taken")

	readLate()
	require.Eventually(t, func() bool { return len(n.plane.reportsSince(0, nodeproto.ReportFinished)) > 1 },
		silenceWait, time.Millisecond, "the first send and the one after the hello are read")
	for _, r := range n.plane.reportsSince(0, nodeproto.ReportFinished) {
		assert.Equal(t, queued[0].ReportID, r.ReportID)
	}
}

// Scenario: a worker finishes just as it is released. Its final report is queued, so its Dispatch stays held for it
// and is not said to be released.
func TestAWorkerThatFinishesWhileReleasedStillSettles(t *testing.T) {
	t.Parallel()

	n := newSilentNode(t, "dsp_1")
	n.prepare()
	n.runner.releasing = func(id string) {
		assert.NoError(t, n.d.worker(id).Finished(t.Context(), nodeproto.Finished{Summary: "done"}))
	}
	n.start()
	n.plane.saysKept("dsp_1", true)
	n.plane.silent()

	hellos, _, _ := n.plane.count()
	n.jumps(15*time.Minute, 15*time.Minute)
	hello, _ := n.plane.nextHello(hellos)
	assert.Equal(t, []string{"dsp_1"}, hello.Held)
	assert.Empty(t, hello.Claims)
	assert.Empty(t, n.logs.lines("node.silence_released"))
}

// Scenario: the daemon restarts while the control plane is away. The count starts afresh, the permission is kept, and
// at the limit the worker is released though this process never followed it.
func TestARestartedDaemonReleasesAWorkerItDoesNotFollow(t *testing.T) {
	t.Parallel()

	n := newSilentNode(t, "dsp_1", "dsp_2")
	n.plane.set(func() { n.plane.answer = n.plane.permitting(nodeproto.SilentReleasePermitted, "dsp_1") })
	n.run()
	n.plane.saysKept("dsp_1", true)
	n.plane.set(func() { n.plane.down = true })
	n.stop()

	n.clock.advance(10*time.Minute, 10*time.Minute)
	n.run()
	n.tick()
	n.passes(14*time.Minute + 59*time.Second)
	assert.Empty(t, n.runner.seen())

	n.jumps(time.Second, time.Second)
	n.releases("dsp_1")
	assert.Equal(t, []string{"release dsp_1"}, n.runner.seen())
}

// Scenario: the limit passes while a permitted worker is still being started. The start is canceled as a release at
// hello cancels it, and nothing of it is reported: no stop was asked, so a "stopped" would be refused and its Dispatch
// would stay open.
func TestAWorkerBeingStartedIsReleased(t *testing.T) {
	t.Parallel()

	n := newSilentNode(t)
	n.prepare()
	n.runner.startErr = errors.New("the start was canceled")
	// The canceled start returns before the release does.
	n.runner.releasing = func(string) { n.d.starting.Wait() }
	n.start()
	n.plane.nextHello(0)
	require.Eventually(t, func() bool { _, beats, _ := n.plane.count(); return beats > 0 }, silenceWait, time.Millisecond)
	n.plane.say(nodeproto.TypeOffer, nodeproto.Offer{DispatchID: "dsp_new"})
	n.plane.saysKept("dsp_new", true)

	hellos, _, _ := n.plane.count()
	n.plane.silent()
	n.jumps(15*time.Minute, 15*time.Minute)
	n.releases("dsp_new")
	hello, _ := n.plane.nextHello(hellos)
	assert.Empty(t, hello.Held)

	n.d.starting.Wait()
	require.ErrorIs(t, n.runner.canceledBy(), ErrReleased)
	pending, err := n.db.Pending(t.Context())
	require.NoError(t, err)
	assert.Empty(t, pending)
}

// ReleaseWhileEndingForTest runs a daemon that holds id over workers, and has its limit pass once ending is closed. It
// returns the hello after the release and what the outbox holds then, for the external tests that run a real Supervisor.
func ReleaseWhileEndingForTest(t *testing.T, id string, workers Runner, ending <-chan struct{}) (
	nodeproto.HelloRequest, []nodeproto.Report,
) {
	t.Helper()

	n := newSilentNode(t, id)
	n.workers = workers
	n.run()
	n.plane.saysKept(id, true)

	select {
	case <-ending:
	case <-time.After(silenceWait):
		t.Fatal("the worker does not end")
	}

	hellos, _, _ := n.plane.count()
	n.plane.silent()
	n.jumps(SilenceLimit, SilenceLimit)
	hello, _ := n.plane.nextHello(hellos)

	pending, err := n.db.Pending(t.Context())
	require.NoError(t, err)
	assert.Empty(t, n.logs.lines("node.silence_released"))

	return hello, pending
}

// Scenario: a beat's answer brings a stop, an answer and a message, and the node's state cannot be written. What the
// answer brought is still acted on, as the control plane may not say it again before the worker goes on.
func TestABeatIsActedOnThoughItsPermissionCannotBeKept(t *testing.T) {
	t.Parallel()

	n := newSilentNode(t, "dsp_1")
	n.prepare()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	err := n.d.beat(ctx, nodeproto.Report{DispatchID: "dsp_1", Epoch: 1}, mustJSON(nodeproto.Beat{
		StopRequested: true, SilentRelease: nodeproto.SilentReleasePermitted,
		Answers: []nodeproto.Question{{}}, Messages: []nodeproto.SteerMessage{{}},
	}))
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, []string{"stop dsp_1", "answer dsp_1", "steer dsp_1"}, n.runner.seen())
}
