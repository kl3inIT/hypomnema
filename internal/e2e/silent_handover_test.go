package e2e

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/nodeapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/node/daemon"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// The acceptance cases of issue #2929, part 4, that need both sides: the real control plane, with silent_handover on,
// and the real daemon, whose line the test cuts. Only the test moves their clocks, which part when the node freezes.

// silentWait bounds what happens in real time, the daemon's own back-off before it connects again included.
const silentWait = 20 * time.Second

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(d)
}

// line is the network between the node and the control plane.
type line struct {
	listener net.Listener
	target   string
	mu       sync.Mutex
	cut      bool
	conns    []net.Conn
}

func newLine(t *testing.T, target string) *line {
	t.Helper()

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	l := &line{listener: listener, target: target}
	t.Cleanup(func() {
		_ = listener.Close()
		l.set(true)
	})

	go l.accept(context.WithoutCancel(t.Context()))

	return l
}

func (l *line) accept(ctx context.Context) {
	for {
		near, err := l.listener.Accept()
		if err != nil {
			return
		}

		far, err := (&net.Dialer{}).DialContext(ctx, "tcp", l.target)

		l.mu.Lock()
		if err != nil || l.cut {
			_ = near.Close()
			if far != nil {
				_ = far.Close()
			}
			l.mu.Unlock()

			continue
		}
		l.conns = append(l.conns, near, far)
		l.mu.Unlock()

		pipe := func(to, from net.Conn) {
			_, _ = io.Copy(to, from)
			_ = to.Close()
		}
		go pipe(near, far)
		go pipe(far, near)
	}
}

// set cuts the line, with every connection on it, or mends it.
func (l *line) set(cut bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.cut = cut
	if cut {
		for _, c := range l.conns {
			_ = c.Close()
		}
		l.conns = nil
	}
}

// silentRig is a control plane with a node run by the real daemon and another that is only said to be in contact.
type silentRig struct {
	t     *testing.T
	clock *testClock
	// nodeClock is the node's; it stands still once the node is frozen.
	nodeClock *testClock
	frozen    bool
	// serving counts the requests the control plane is answering, the node's connection among them.
	serving atomic.Int64
	restart func()
	// handover is the switch silent_handover of the control plane that restart starts.
	handover bool
	svc      *orchestration.Service
	handler  atomic.Pointer[http.ServeMux]
	count    func(query string, args ...any) int
	line     *line
	url      string
	state    *statedb.DB
	runner   *fakeRunner
	ticks    chan time.Time
	node     string
	other    string
	run      orchestration.Run
	// pushes numbers the reports of moreBeats.
	pushes int
}

func newSilentRig(t *testing.T) *silentRig { return newSilentRigWith(t, true) }

func newSilentRigWith(t *testing.T, handover bool) *silentRig {
	t.Helper()

	ctx := t.Context()
	logger := slog.New(slog.DiscardHandler)
	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	start := time.Date(2026, 12, 25, 8, 0, 0, 0, time.UTC)
	r := &silentRig{
		t: t, clock: &testClock{now: start}, nodeClock: &testClock{now: start},
		runner: newFakeRunner(), ticks: make(chan time.Time), handover: handover,
		count: func(query string, args ...any) (n int) {
			require.NoError(t, db.QueryRowContext(ctx, query, args...).Scan(&n))

			return n
		},
	}
	r.restart = func() {
		r.svc = orchestration.New(db, r.clock, platform.NewID, orchestration.WithSilentHandover(r.handover))
		gateway := modelgateway.New(db, r.clock, platform.NewID, fakeGatewayProvider("http://127.0.0.1:0"),
			func(context.Context, string) (string, error) { return "", nil })
		_, err := gateway.ApplyModel(ctx, "name: "+workerModel+"\ntargets: [{provider: fake, model: fake-upstream}]\n")
		require.NoError(t, err)

		svc := r.svc
		mux := http.NewServeMux()
		nodeapi.New(svc, logger).WithModelKeys(func(ctx context.Context, id, model string) (string, bool) {
			key, err := gateway.AddDispatchKey(ctx, id, model)

			return key, err == nil
		}).WithAgentKeys(func(ctx context.Context, id string, uses []string) (string, bool) {
			key, err := svc.AddAgentSession(ctx, id, uses)

			return key, err == nil
		}).Register(mux)
		modelgateway.NewServer(gateway, logger, modelgateway.Config{}).Register(mux)
		agentapi.New(svc, func(context.Context, string, string) (agentapi.Token, error) {
			return agentapi.Token{}, nil
		}, logger).Register(mux)
		r.handler.Store(mux)
	}

	first := orchestration.New(db, r.clock, platform.NewID)
	_, err = first.Profiles().ApplyProvider(ctx, "",
		"name: fake\nkind: openai_compatible\nmodels: [fake-upstream]\napi_key_ref: vault:fake\nbase_url: http://127.0.0.1:0/v1\n")
	require.NoError(t, err)
	_, err = first.Profiles().ApplyProvider(ctx, "",
		"name: gateway\nkind: model_gateway\nmodels: ["+workerModel+"]\n")
	require.NoError(t, err)
	r.restart()
	_, _, err = r.svc.Profiles().ApplyProfile(ctx, "",
		"name: implementer\ndescription: d\nruntime: claude\nmodel: {provider: gateway, name: "+workerModel+"}\n")
	require.NoError(t, err)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.serving.Add(1)
		defer r.serving.Add(-1)
		r.handler.Load().ServeHTTP(w, req)
	}))
	t.Cleanup(srv.Close)
	r.url = srv.URL
	r.line = newLine(t, srv.Listener.Addr().String())

	node, token, err := r.svc.AddNode(ctx, "node_a", 4)
	require.NoError(t, err)
	r.node = node.ID
	r.startDaemon(token)

	r.run, err = r.svc.CreateRun(ctx, orchestration.NewRun{
		Objective: "o", CreatedBy: "owner", Repo: "kl3inIT/second-bite",
	})
	require.NoError(t, err)

	return r
}

func (r *silentRig) startDaemon(token string) {
	r.t.Helper()

	var err error
	r.state, err = statedb.Open(r.t.Context(), filepath.Join(r.t.TempDir(), "node", "state.db"), r.nodeClock.Now)
	require.NoError(r.t, err)

	start := r.nodeClock.Now()
	d := daemon.New(daemon.Config{
		URL: "http://" + r.line.listener.Addr().String(), Token: token, WorktreeRoot: "/srv/wt", Version: "test",
		Runtimes:   []nodeproto.RuntimeInfo{{Runtime: "claude", Path: "/usr/local/bin/claude", Version: "2.1.319"}},
		LeaseEvery: 5 * time.Millisecond,
		Silence: daemon.SilenceClocks{
			Now: func() (time.Duration, time.Time) {
				now := r.nodeClock.Now()

				return now.Sub(start), now
			},
			Ticks: func() (<-chan time.Time, func()) { return r.ticks, func() {} },
		},
	}, r.state, r.runner, slog.New(slog.DiscardHandler))

	ctx, cancel := context.WithCancel(context.WithoutCancel(r.t.Context()))
	done := make(chan error, 1)

	go func() { done <- d.Run(ctx) }()

	r.t.Cleanup(func() {
		cancel()
		assert.NoError(r.t, <-done)
		_ = r.state.Close()
	})
}

// cut cuts the node's line and waits until the control plane has handled what the node had sent, so that nothing of it
// is heard once the clock moves.
func (r *silentRig) cut() {
	r.t.Helper()
	r.line.set(true)
	r.eventually("the control plane is done with the connection", func() bool { return r.serving.Load() == 0 })
}

func (r *silentRig) advance(d time.Duration) {
	r.clock.advance(d)
	if !r.frozen {
		r.nodeClock.advance(d)
	}
}

func (r *silentRig) eventually(what string, ok func() bool) {
	r.t.Helper()
	require.Eventually(r.t, ok, silentWait, 2*time.Millisecond, what)
}

func (r *silentRig) dispatch(id string) orchestration.Dispatch {
	r.t.Helper()

	d, err := r.svc.GetDispatch(r.t.Context(), id)
	require.NoError(r.t, err)

	return d
}

// begin runs a worker of the Task on the daemon's node and returns its Dispatch.
func (r *silentRig) begin(nt orchestration.NewTask) string {
	r.t.Helper()

	nt.Profile, nt.Spec = "implementer", nt.Ref
	_, err := r.svc.CreateTasks(r.t.Context(), r.run.ID, []orchestration.NewTask{nt})
	require.NoError(r.t, err)

	var id string
	r.eventually("the Task is placed", func() bool {
		s, err := r.svc.Schedule(r.t.Context())
		require.NoError(r.t, err)
		if len(s.Created) == 1 {
			id = s.Created[0]
		}

		return id != ""
	})

	var worker daemon.Reporter
	r.eventually("the worker starts", func() bool {
		r.runner.mu.Lock()
		defer r.runner.mu.Unlock()
		worker = r.runner.workers[id]

		return worker != nil
	})
	require.NoError(r.t, worker.Started(r.t.Context(), "pid:42@1", "sess_"+nt.Ref, nil))
	r.eventually("its start is recorded", func() bool {
		return r.dispatch(id).Status == orchestration.DispatchRunning
	})

	return id
}

// addOther connects the second node, which then only says that it is there.
func (r *silentRig) addOther() {
	r.t.Helper()

	n, _, err := r.svc.AddNode(r.t.Context(), "node_b", 4)
	require.NoError(r.t, err)
	r.other = n.ID
	require.NoError(r.t, r.svc.NodeHello(r.t.Context(), n.ID, orchestration.Hello{
		WorktreeRoot: "/srv/wt", Runtimes: []orchestration.RuntimeInfo{{Runtime: "claude"}},
	}))
}

// settleOn waits until the node keeps, and has stated, that it may release exactly the Dispatches given.
func (r *silentRig) settleOn(permitted ...string) {
	r.t.Helper()
	require.NoError(r.t, r.svc.PermitReleases(r.t.Context()))

	slices.Sort(permitted)
	r.eventually("the node keeps the permissions it was given", func() bool { return slices.Equal(r.kept(), permitted) })
	r.moreBeats()
	require.ElementsMatch(r.t, permitted, r.kept())
}

func (r *silentRig) kept() []string {
	r.t.Helper()

	held, err := r.state.List(r.t.Context())
	require.NoError(r.t, err)

	var ids []string
	for _, h := range held {
		if h.ReleasePermitted {
			ids = append(ids, h.ID)
		}
	}
	slices.Sort(ids)

	return ids
}

// moreBeats waits until the control plane has handled every beat the node made before now, and later ones of each
// worker. The node queues its beats without waiting for their answers, and the control plane handles what the node says
// in order: once a worker's report made now is recorded, only one round of beats, under way now, may be older.
func (r *silentRig) moreBeats() {
	r.t.Helper()

	held, err := r.state.List(r.t.Context())
	require.NoError(r.t, err)
	require.NotEmpty(r.t, held)

	r.runner.mu.Lock()
	worker := r.runner.workers[held[0].ID]
	r.runner.mu.Unlock()

	const beats = "SELECT count(*) FROM receipts WHERE method = 'heartbeat' AND caller = ?"
	r.pushes++
	head := nodeproto.PublishedHead{
		Branch: "hyp/" + r.dispatch(held[0].ID).TaskID, SHA: fmt.Sprintf("%040d", r.pushes),
	}
	require.NoError(r.t, worker.PublishedHead(r.t.Context(), head))
	r.eventually("the report behind the queued beats", func() bool {
		heads, err := r.svc.ListPublishedHeads(r.t.Context(), r.run.ID)
		require.NoError(r.t, err)

		return slices.ContainsFunc(heads, func(h orchestration.PublishedHead) bool { return h.SHA == head.SHA })
	})

	from := r.count(beats, r.node)
	r.eventually("the node's lease beats", func() bool {
		return r.count(beats, r.node) >= from+3*len(held)
	})
}

// pass lets d go by with only the other node in contact, and returns what the reaper ended as lost.
func (r *silentRig) pass(d time.Duration) []string {
	r.t.Helper()

	const step = 15 * time.Second

	var lost []string
	for range d / step {
		r.advance(step)
		if r.other != "" {
			require.NoError(r.t, r.svc.NodeHeartbeat(r.t.Context(), r.other))
		}
		require.NoError(r.t, r.svc.PermitReleases(r.t.Context()))
		reaped, err := r.svc.Reap(r.t.Context())
		require.NoError(r.t, err)
		lost = append(lost, reaped.Lost...)
	}

	return lost
}

// tick has the node measure its silence.
func (r *silentRig) tick() {
	r.t.Helper()

	select {
	case r.ticks <- time.Time{}:
	case <-time.After(silentWait):
		r.t.Fatal("the node does not measure its silence")
	}
}

func (r *silentRig) released() []string {
	out := r.runner.snapshot().released
	slices.Sort(out)

	return out
}

func (r *silentRig) status(path, key string) int {
	r.t.Helper()

	req, err := http.NewRequestWithContext(r.t.Context(), http.MethodGet, r.url+path, nil)
	require.NoError(r.t, err)
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(r.t, err)
	defer func() { _ = resp.Body.Close() }()

	return resp.StatusCode
}

// keysAnswer checks how the worker's gateway key and agent key, as its node stored them, are answered.
func (r *silentRig) keysAnswer(keys nodeproto.Offer, want int) {
	r.t.Helper()
	assert.Equal(r.t, want, r.status("/v1/models", keys.ModelKey), "a model request")
	assert.Equal(r.t, want, r.status(agenttool.PathConnections, keys.AgentKey), "an agent API request")
}

func (r *silentRig) offer(id string) nodeproto.Offer {
	r.t.Helper()

	h, err := r.state.Get(r.t.Context(), id)
	require.NoError(r.t, err)

	return h.Offer
}

func (r *silentRig) silences(id string) int {
	r.t.Helper()

	return r.count("SELECT node_silences FROM tasks WHERE id = ?", r.dispatch(id).TaskID)
}

func (r *silentRig) notices(kind string) int {
	r.t.Helper()

	return r.count("SELECT count(*) FROM events WHERE kind = 'escalation' AND json_extract(payload, '$.kind') = ?", kind)
}

// Scenario (acceptance 1): the node's line is cut. At 15:00 on its clock it releases the worker it was permitted to;
// at 17:00 the control plane ends the Dispatch, refuses both of the worker's keys from that commit, and gives the Task
// to the other node.
func TestASilentNodesWorkerIsReleasedAndItsTaskHandedOver(t *testing.T) {
	t.Parallel()

	r := newSilentRig(t)
	id := r.begin(orchestration.NewTask{Ref: "a"})
	r.addOther()
	r.settleOn(id)
	keys := r.offer(id)
	r.cut()

	require.Empty(t, r.pass(daemon.SilenceLimit-15*time.Second))
	r.tick()
	r.tick()
	require.Empty(t, r.released(), "not before the node's limit")
	require.Empty(t, r.pass(15*time.Second))
	r.tick()
	r.eventually("the node releases its worker", func() bool { return slices.Equal(r.released(), []string{id}) })

	require.Empty(t, r.pass(orchestration.SilentHandoverAfter-daemon.SilenceLimit-15*time.Second))
	r.keysAnswer(keys, http.StatusOK)
	require.Equal(t, []string{id}, r.pass(15*time.Second))
	r.keysAnswer(keys, http.StatusUnauthorized)

	d := r.dispatch(id)
	assert.Equal(t, orchestration.DispatchFailed, d.Status)
	assert.Equal(t, orchestration.FailureLost, d.FailureClass)
	assert.Equal(t, 1, r.silences(id))
	assert.Equal(t, 1, r.notices("silent_handover"))

	r.pass(time.Minute)
	s, err := r.svc.Schedule(t.Context())
	require.NoError(t, err)
	require.Len(t, s.Created, 1)
	assert.Equal(t, r.other, r.dispatch(s.Created[0]).NodeID)
}

// Scenario (acceptance 6): the control plane is out of reach for 20 minutes and then starts again. At 15:00 the node
// releases only the worker it was permitted to. The control plane ends nothing for the silence: the node's hello ends
// the released one, and the pinned one is reattached.
func TestAnUnreachableControlPlaneEndsNothingEarly(t *testing.T) {
	t.Parallel()

	r := newSilentRig(t)
	free := r.begin(orchestration.NewTask{Ref: "free"})
	pinned := r.begin(orchestration.NewTask{Ref: "pinned", Node: r.node})
	r.addOther()
	r.settleOn(free)
	r.cut()

	r.advance(daemon.SilenceLimit - time.Second)
	r.tick()
	r.tick()
	require.Empty(t, r.released())
	r.advance(time.Second)
	r.tick()
	r.eventually("the node releases one worker", func() bool { return len(r.released()) > 0 })

	r.advance(20*time.Minute - daemon.SilenceLimit)
	r.restart()
	reaped, err := r.svc.Reap(t.Context())
	require.NoError(t, err)
	require.Empty(t, reaped.Lost)
	require.ElementsMatch(t, []string{free, pinned}, reaped.Unknown)

	r.line.set(false)
	r.eventually("the pinned worker is reattached", func() bool {
		return r.dispatch(pinned).Status == orchestration.DispatchRunning
	})
	assert.Equal(t, []string{free}, r.released())
	assert.Equal(t, orchestration.FailureLost, r.dispatch(free).FailureClass)
	assert.Zero(t, r.silences(free))
	assert.Zero(t, r.notices("silent_handover"))
}

// Scenario (acceptance 7): a worker whose request waits for the owner, and one whose Task names the node. The first
// loses the permission it had. The node releases neither at its limit, nothing ends early, and the node back at 16:00
// reattaches both.
func TestAWorkerThatMayNotBeReleasedIsReattached(t *testing.T) {
	t.Parallel()

	r := newSilentRig(t)
	asks := r.begin(orchestration.NewTask{Ref: "asks"})
	pinned := r.begin(orchestration.NewTask{Ref: "pinned", Node: r.node})
	r.addOther()
	r.settleOn(asks)

	_, granted, err := r.svc.AskApproval(t.Context(), orchestration.NewApproval{
		Integration: "google", Label: "work", Action: "drive.share", ActionName: "Share a file", DispatchID: asks,
		AskedBy: "worker", Title: "Share a file", MatchHash: "digest",
	})
	require.NoError(t, err)
	require.False(t, granted)
	r.settleOn()
	r.cut()

	require.Empty(t, r.pass(16*time.Minute))
	r.tick()
	r.tick()
	require.Empty(t, r.released())

	r.line.set(false)
	for _, id := range []string{asks, pinned} {
		r.eventually("the worker is reattached", func() bool {
			return r.dispatch(id).Status == orchestration.DispatchRunning
		})
		assert.Zero(t, r.silences(id))
	}
	assert.Empty(t, r.released())
}

// Scenario (acceptance 9): the node was frozen: it released nothing, and wakes at 40:00, after its work was handed
// over. Its worker's keys are refused, its finish and the evidence of a push it made too, and its hello is told to
// release the worker.
func TestAWokenNodeFindsItsWorkHandedOver(t *testing.T) {
	t.Parallel()

	r := newSilentRig(t)
	id := r.begin(orchestration.NewTask{Ref: "a"})
	r.addOther()
	r.settleOn(id)
	keys, epoch := r.offer(id), r.dispatch(id).Epoch
	r.cut()
	r.frozen = true
	require.Equal(t, []string{id}, r.pass(40*time.Minute))
	require.Empty(t, r.released())

	r.keysAnswer(keys, http.StatusUnauthorized)
	call := func() orchestration.NodeCall {
		return orchestration.NodeCall{NodeID: r.node, DispatchID: id, Epoch: epoch, RequestID: platform.NewID("req")}
	}
	require.ErrorIs(t, r.svc.ReportFinished(t.Context(), call(), orchestration.Outcome{
		Result: orchestration.Result{Summary: "done"},
	}), orchestration.ErrConflict)
	require.ErrorIs(t, r.svc.RecordPublishedHead(t.Context(), call(), orchestration.PublishedHead{
		Branch: "hyp/" + r.dispatch(id).TaskID, SHA: strings.Repeat("a", 40),
	}), orchestration.ErrConflict)

	r.line.set(false)
	r.eventually("the woken node releases the worker", func() bool { return slices.Contains(r.released(), id) })
	r.eventually("and forgets its Dispatch", func() bool {
		held, err := r.state.List(t.Context())
		require.NoError(t, err)

		return len(held) == 0
	})
	assert.Equal(t, orchestration.DispatchFailed, r.dispatch(id).Status)
	assert.Equal(t, 1, r.silences(id))
}

// Scenario (acceptance 11): the other node leaves after the permission was delivered. The node releases the worker at
// its limit all the same, and is back at 16:00: its hello ends the Dispatch, and the Task is retried by today's rules.
func TestAReleaseWithoutAnotherNodeEndsAtTheHello(t *testing.T) {
	t.Parallel()

	r := newSilentRig(t)
	id := r.begin(orchestration.NewTask{Ref: "a"})
	r.addOther()
	r.settleOn(id)
	require.NoError(t, r.svc.DrainNode(t.Context(), r.other))
	r.cut()

	require.Empty(t, r.pass(daemon.SilenceLimit))
	r.tick()
	r.eventually("the node releases its worker", func() bool { return slices.Equal(r.released(), []string{id}) })
	require.Empty(t, r.pass(time.Minute))
	require.Equal(t, orchestration.DispatchUnknown, r.dispatch(id).Status)

	r.line.set(false)
	r.eventually("the hello ends the Dispatch", func() bool {
		return r.dispatch(id).Status == orchestration.DispatchFailed
	})
	assert.Equal(t, orchestration.FailureLost, r.dispatch(id).FailureClass)
	assert.Zero(t, r.silences(id))

	task, err := r.svc.GetTask(t.Context(), r.dispatch(id).TaskID)
	require.NoError(t, err)
	assert.Equal(t, orchestration.TaskReady, task.Status)
	assert.Equal(t, 1, task.FailureCount)
}
