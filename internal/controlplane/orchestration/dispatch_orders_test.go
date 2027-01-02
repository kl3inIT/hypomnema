package orchestration

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"pgregory.net/rapid"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// ordersSeed and ordersCases fix what CI runs, so a pull request never fails on an order its base was not tried with.
const (
	ordersSeed  = 2
	ordersCases = 150
	ordersSteps = 130

	// How often a worker fails or loops, drawn for each case: no Task would run out of tries if it were always rare.
	failsRarely, failsOften = 2, 60
)

// TestGeneratedOrdersOfRunTaskAndDispatchEvents runs generated orders of what happens to Runs, Tasks and Dispatches
// (issue #3097) on the real service and a real SQLite file, with the node of dispatch_orders_node_test.go, and checks
// five rules after each step:
//
//  1. a Task has at most one Dispatch that has not ended;
//  2. when a worker has finished, its result is recorded, or its Task runs again with a clear reason; a canceled Task
//     ends canceled, and one out of tries ends failed with the reason;
//  3. a final state never changes;
//  4. a report from an older epoch changes nothing, but for a reattach sent again;
//  5. the same report sent twice has the effect of one.
//
// A rule is never weakened to pass: an order that breaks one is a bug, or the node here is not the real one. Its shape
// is Temporal's (chasm/lib/scheduler/schedulertest: property_test.go, CheckInvariants).
//
// A long run, and a failure again, with what the failure prints:
//
//	go test ./internal/controlplane/orchestration -run TestGeneratedOrders -v -timeout 2h -rapid.checks=50000 -rapid.seed=1
//	go test ./internal/controlplane/orchestration -run TestGeneratedOrders -v -rapid.failfile=<file>
func TestGeneratedOrdersOfRunTaskAndDispatchEvents(t *testing.T) {
	t.Parallel()

	fixed := fixCases(t)
	template, node := ordersTemplate(t)
	dir := filepath.Join(t.TempDir(), "case")
	seen := map[string]int{}

	rapid.Check(t, func(rt *rapid.T) {
		m := newOrders(t, rt, dir, template, node, seen)
		defer m.close()

		for range evenly(ordersSteps).Draw(rt, "steps") {
			steps := m.steps()
			m.run(steps[evenly(len(steps)).Draw(rt, "step")])
		}

		m.quiesce()
		m.countEnds()
	})

	for _, name := range slices.Sorted(maps.Keys(seen)) {
		t.Logf("%6d  %s", seen[name], name)
	}

	// Orders that reach nothing break nothing. Only the fixed cases are held to it.
	if fixed {
		for _, name := range ordersReached {
			require.NotZero(t, seen[name], "no order reached %q", name)
		}
	}
}

// ordersReached is what the fixed cases must reach: all that they reach five times or more. "repeated: reattach" and
// "task ended: failed" come a few times only, and are in the counts printed. A Dispatch never ends abandoned, as nothing
// in the service asks for it, nor gated here: questions are not steps. When a change of the service makes one
// unreached, change the weights in steps or the seed, not this list.
var ordersReached = []string{
	"step: create a run", "step: create a task", "step: create a dispatch by hand", "step: schedule", "step: push",
	"step: cancel a task", "step: cancel a run", "step: finish a run", "step: reap", "step: time passes",
	"step: the control plane restarts", "step: the control plane takes a message", "step: a late report arrives",
	"step: a report arrives again", "step: a report from an older epoch",
	"step: a report of an ended dispatch", "step: the node takes a message",
	"step: the node goes on", "step: the node says hello", "step: the node beats", "step: the connection drops",
	"step: the node restarts", "step: a worker is launched", "step: a worker says it started",
	"step: a worker finishes", "step: a worker fails", "step: a worker loops", "step: a worker's process exits",
	"step: the node reads the exit",
	"taken: accept", "taken: started", "taken: heartbeat", "taken: reattach", "taken: finished", "taken: exited",
	"taken: stopped", "refused: accept", "refused: heartbeat", "refused: finished", "refused: reattach",
	"older epoch: finished", "older epoch: started", "older epoch: heartbeat", "older epoch: exited",
	"older epoch: stopped", "older epoch: accept", "repeated: accept", "repeated: started", "repeated: finished",
	"repeated: heartbeat",
	"dispatch was: queued", "dispatch was: starting", "dispatch was: running", "dispatch was: stopping",
	"dispatch was: unknown", "dispatch was: stop_unknown",
	"dispatch ended: succeeded", "dispatch ended: failed", "dispatch ended: canceled", "dispatch ended: expired",
	"task ended: succeeded", "task ended: canceled",
	"run ended: finished", "run ended: canceled",
	"finished result: recorded", "finished result: task canceled", "finished result: task runs again",
}

// fixCases makes the cases the same in every run, unless the command line or rapid's environment chose some.
func fixCases(t *testing.T) bool {
	t.Helper()

	for _, name := range []string{"rapid.seed", "rapid.checks", "rapid.failfile"} {
		if f := flag.Lookup(name); f.Value.String() != f.DefValue || os.Getenv(envOf(name)) != "" {
			return false
		}
	}

	require.NoError(t, flag.Set("rapid.seed", fmt.Sprint(ordersSeed)))
	require.NoError(t, flag.Set("rapid.checks", fmt.Sprint(ordersCases)))

	return true
}

// evenly draws one of n numbers from 0, each as often. rapid's own ranges and samples draw small numbers far more
// often, so most steps would never come.
func evenly(n int) *rapid.Generator[int] {
	return rapid.Custom(func(t *rapid.T) int {
		v := 0
		for range 12 {
			v <<= 1
			if rapid.Bool().Draw(t, "bit") {
				v++
			}
		}

		return v % n
	})
}

func one[T any](t *rapid.T, of []T, label string) T { return of[evenly(len(of)).Draw(t, label)] }

func envOf(name string) string { return strings.ToUpper(strings.ReplaceAll(name, ".", "_")) }

// ordersTemplate is the file each case starts from: a world with its node and profiles.
func ordersTemplate(t *testing.T) ([]byte, string) {
	t.Helper()

	w := newWorld(t)

	path := filepath.Join(t.TempDir(), "orders.db")
	_, err := w.db.ExecContext(t.Context(), "VACUUM INTO ?", path)
	require.NoError(t, err)

	require.NoError(t, os.Chmod(path, 0o600))

	// Opened once, the file is in WAL mode already and a case's own opening writes nothing.
	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: path})
	require.NoError(t, err)
	require.NoError(t, db.Close())

	file, err := os.ReadFile(path) //nolint:gosec // the file just written
	require.NoError(t, err)

	return file, w.node.ID
}

// TestAFinishedResultOutlivesALostReattachAnswer is the order of issue #3103, which the generated fixed cases do not
// meet: the worker finishes after the hello that claimed it and before its start is acknowledged, so its result waits
// while the reattach goes, and the reattach's answer is lost. It is one case: every draw reads from zero bytes.
func TestAFinishedResultOutlivesALostReattachAnswer(t *testing.T) {
	t.Parallel()

	template, node := ordersTemplate(t)
	dir := filepath.Join(t.TempDir(), "case")

	// rapid skips a case that draws more than it was given, and a skip must not pass for this test.
	t.Cleanup(func() { assert.False(t, t.Skipped(), "the case drew more than its input holds") })

	rapid.MakeFuzz(func(rt *rapid.T) {
		seen := map[string]int{}

		m := newOrders(t, rt, dir, template, node, seen)
		defer m.close()

		step := func(name string) {
			steps := m.steps()
			i := slices.IndexFunc(steps, func(s orderStep) bool { return strings.HasPrefix(s.name, name) })
			if i < 0 {
				rt.Fatalf("no step %q", name)
			}

			m.run(steps[i])
		}

		for _, name := range []string{
			"schedule", "the node says hello", "the node goes on: open the socket", "push", "the node takes a message",
			"the control plane takes a message", "the node takes a message", "the node goes on: take the epoch",
			"the node goes on: settle the report", "a worker is launched", "a worker says it started",
			"the control plane takes a message", "a worker finishes", "a worker's process exits",
		} {
			step(name)
		}

		// The start's answer is lost with the connection; the leases run out.
		m.drop()
		m.clock.now = m.clock.now.Add(LeaseDuration + time.Second)
		m.reap()
		m.check()

		for _, name := range []string{
			"the node says hello", "the node reads the exit", "the node goes on: queue a reattach",
			"the node goes on: adopt",
			"the node goes on: open the socket",
			"the control plane takes a message", // started
			"the control plane takes a message", // reattach
			"the node takes a message",          // the start's answer, and not the reattach's
			"the node goes on: settle the report",
		} {
			step(name)
		}

		m.drop()
		m.quiesce()

		require.Equal(rt, 1, seen["finished result: recorded"])
	})(t, make([]byte, 1<<16))
}

// orders is one case: the service, its database, the node and what the rules remember.
type orders struct {
	t    *testing.T
	rt   *rapid.T
	dir  string
	s    *Service
	db   *sql.DB
	node string
	n    *orderNode
	ids  int
	// clock is the one clock of the service and the case.
	clock *fakeClock
	seen  map[string]int

	// offered and stopped are what the session of the control plane already sent (nodeapi session).
	offered, stopped map[string]bool
	// late are the reports that were on their way when a connection dropped and that still arrive.
	late []report
	// taken are the reports the control plane took, with what it answered.
	taken []takenReport
	was   state
	// said are the results of the workers that finished, by Dispatch, until the rule on them was judged.
	said map[string]string
	// again are the Dispatches whose worker finished and whose Task was given back to run again.
	again []string
	items int64
	// looped are the Dispatches with such a transcript: tool results, and no success among them.
	looped map[string]bool
	// failing is failsRarely or failsOften.
	failing int
}

type takenReport struct {
	report

	answered ack
}

type orderStep struct {
	name string
	do   func()
}

func newOrders(t *testing.T, rt *rapid.T, dir string, template []byte, node string, seen map[string]int) *orders {
	t.Helper()

	// One case runs at a time, and close removes what it left.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		rt.Fatalf("making a directory: %v", err)
	}

	m := &orders{
		t: t, rt: rt, dir: dir, node: node, clock: &fakeClock{now: t0}, seen: seen, ids: 1000, said: map[string]string{},
		looped:  map[string]bool{},
		failing: one(rt, []int{failsRarely, failsRarely, failsOften}, "failing"),
	}
	m.n = newOrderNode(func() string { return m.newID("rep") })

	if err := os.WriteFile(m.path(), template, 0o600); err != nil {
		rt.Fatalf("copying the template: %v", err)
	}

	m.startControlPlane()
	m.check()
	m.createTask()

	return m
}

func (m *orders) path() string { return filepath.Join(m.dir, "hypomnema.db") }

func (m *orders) newID(prefix string) string {
	m.ids++

	return fmt.Sprintf("%s_%04d", prefix, m.ids)
}

// startControlPlane opens the file as the process does when it starts: nothing but the file is left.
func (m *orders) startControlPlane() {
	db, err := sqlitetest.Open(m.t.Context(), sqlite.Config{Path: m.path()})
	m.ok(err)

	m.db = db
	m.s = New(db, m.clock, m.newID)
	m.s.random = func() float64 { return 0.5 }
	m.newSession()
}

func (m *orders) newSession() { m.offered, m.stopped = map[string]bool{}, map[string]bool{} }

func (m *orders) close() {
	_ = m.db.Close()
	_ = os.RemoveAll(m.dir)
}

func (m *orders) ctx() context.Context { return m.t.Context() }

func (m *orders) ok(err error) {
	m.rt.Helper()

	if err != nil {
		m.rt.Fatalf("unexpected error: %v", err)
	}
}

// refused is whether err is the service refusing a call; any other error fails the case (nodeapi permanent).
func (m *orders) refused(err error) bool {
	m.rt.Helper()

	if errors.Is(err, ErrConflict) || errors.Is(err, ErrInvalid) || errors.Is(err, ErrNotFound) ||
		errors.Is(err, ErrUnavailable) || errors.Is(err, ErrCoolingDown) {
		return true
	}

	m.ok(err)

	return false
}

// run does a step and checks the rules.
func (m *orders) run(s orderStep) {
	m.rt.Logf("%s  %s", m.clock.now.Format("15:04:05"), s.name)
	m.seen["step: "+strings.SplitN(s.name, ":", 2)[0]]++
	s.do()
	m.check()
}

// steps are the steps that can happen now, those that carry a Dispatch on named more often, as Temporal's are.
func (m *orders) steps() []orderStep {
	var out []orderStep

	add := func(weight int, can bool, name string, do func()) {
		for range weight {
			if can {
				out = append(out, orderStep{name, do})
			}
		}
	}

	runs, tasks := m.was["runs"], m.was["tasks"]

	// The control plane.
	add(1, len(runs) < 2, "create a run", m.createRun)
	add(1, len(tasks) < 3, "create a task", m.createTask)
	ready, tried := m.any("tasks", string(TaskReady)), len(m.was["dispatches"]) > 0
	add(12, ready, "schedule", func() {
		_, err := m.s.Schedule(m.ctx())
		m.ok(err)
	})
	add(2, ready, "create a dispatch by hand", m.createDispatch)
	add(1, tried, "cancel a task", func() { m.refused(m.s.CancelTask(m.ctx(), m.drawID("tasks"), AddressOwner)) })
	add(1, len(m.was["dispatches"]) > 1, "cancel a run", func() {
		m.refused(m.s.CancelRun(m.ctx(), m.drawID("runs"), AddressOwner))
	})
	add(1, tried, "finish a run", func() { m.refused(m.s.FinishRun(m.ctx(), m.drawID("runs"))) })
	passes, reaps, back, drops := 4, 3, 40, 1
	if m.failing == failsRarely {
		drops += 5 * len(m.n.held) // the other cases are for three attempts in a row
	}

	switch {
	case !m.n.open && len(m.n.held) > 0:
		// A node that holds work is often away for longer than its leases, as a laptop that sleeps.
		passes, reaps, back = 30, 30, 15
	case ready:
		passes = 12 // its back-off may hold it
	}

	add(reaps, true, "reap", m.reap)
	add(passes, true, "time passes", func() {
		d := one(m.rt, []time.Duration{
			time.Second, time.Second, 20 * time.Second, 20 * time.Second, 20 * time.Second, StopTimeout, StopTimeout,
			LeaseDuration, LeaseDuration, LeaseDuration, LeaseDuration, QueueTimeout, SilentCancelAfter, UnknownTimeout,
		}, "for")
		m.clock.now = m.clock.now.Add(d)
	})
	add(1, true, "the control plane restarts", func() {
		m.ok(m.db.Close())
		m.drop()
		m.startControlPlane()
	})
	add(40, m.n.open && m.unsaid(), "push", m.push)
	add(40, len(m.n.out) > 0, "the control plane takes a message", m.takeNext)
	add(3, len(m.late) > 0, "a late report arrives", func() {
		r := m.late[0]
		m.late = m.late[1:]
		m.deliver(r)
	})
	add(2, len(m.taken) > 0, "a report arrives again", func() {
		m.deliver(one(m.rt, m.taken, "which").report)
	})
	add(2, tried, "a report from an older epoch", m.olderReport)
	add(2, len(m.ended()) > 0, "a report of an ended dispatch", m.endedReport)

	// The node.
	add(40, len(m.n.in) > 0 && len(m.n.todo) == 0, "the node takes a message", m.n.receive)

	if len(m.n.todo) > 0 {
		add(40, true, "the node goes on: "+m.n.todo[0].name, m.nodeGoesOn)
	}

	add(back, !m.n.open && len(m.n.todo) == 0, "the node says hello", m.hello)
	add(3, m.n.open, "the node beats", m.n.beat)
	add(drops, m.n.open, "the connection drops", m.drop)
	add(1, true, "the node restarts", func() {
		m.drop()
		m.n.restart()
	})

	m.workerSteps(add)

	return out
}

// workerSteps are what the workers of the Dispatches held can do.
func (m *orders) workerSteps(add func(weight int, can bool, name string, do func())) {
	for _, h := range m.n.held {
		id, w := h.id, m.n.workers[h.id]
		runs := w != nil && !w.exited
		turn := runs && w.said == "" && !w.failed
		followed := m.n.known[id] && !m.n.starting[id] && h.state == heldAccepted

		add(40, m.n.starting[id], "a worker is launched: "+id, func() { m.n.launch(id) })
		add(40, followed && w != nil && !h.startQueued, "a worker says it started: "+id, func() { m.n.started(id) })
		add(8, turn, "a worker finishes: "+id, func() { m.finish(id, w) })
		add(m.failing, turn, "a worker fails: "+id, func() { w.failed = true })
		add(m.failing, turn && m.n.open && h.startQueued, "a worker loops: "+id, func() {
			m.n.send(report{id: m.newID("items"), kind: sendItems, dispatch: id})
		})
		add(2, turn, "a worker's process exits: "+id+", with nothing said", func() { w.exited = true })
		add(20, runs && (!turn || m.n.stopping[id]), "a worker's process exits: "+id, func() { w.exited = true })
		// A worker's start is read from its journal before its exit is; one that says nothing of it never started.
		add(20, followed && (w == nil || (w.exited && (h.startQueued || w.said == ""))),
			"the node reads the exit: "+id, func() { m.n.ended(id) })
	}
}

func (m *orders) any(table, status string) bool {
	for id := range m.was[table] {
		if m.text(table, id, "status") == status {
			return true
		}
	}

	return false
}

// unsaid is whether a push would send something.
func (m *orders) unsaid() bool {
	for id := range m.was["dispatches"] {
		switch DispatchStatus(m.text("dispatches", id, "status")) {
		case DispatchQueued:
			if !m.offered[id] {
				return true
			}
		case DispatchStopping:
			if !m.stopped[id] {
				return true
			}
		default:
		}
	}

	return false
}

func (m *orders) drawID(table string) string {
	return one(m.rt, slices.Sorted(maps.Keys(m.was[table])), table)
}

func (m *orders) createRun() {
	_, err := m.s.CreateRun(m.ctx(), NewRun{Objective: "an objective", CreatedBy: "owner"})
	m.ok(err)
	m.check()
}

func (m *orders) createTask() {
	nt := NewTask{Ref: "x", Profile: "implementer", Spec: "x"}
	run := m.drawID("runs")

	for _, id := range slices.Sorted(maps.Keys(m.was["tasks"])) {
		if m.was["tasks"][id]["run_id"] == run && rapid.Bool().Draw(m.rt, "depends") {
			nt.DependsOn = []string{id}
		}
	}

	_, err := m.s.CreateTasks(m.ctx(), run, []NewTask{nt})
	m.refused(err)
	m.check()
}

func (m *orders) createDispatch() {
	_, err := m.s.CreateDispatch(m.ctx(), m.drawID("tasks"), DispatchSpec{
		NodeID: m.node, Worktree: "/srv/wt/a", Runtime: "claude", AccountRef: profilestore.GatewayAccountRef,
	})
	m.refused(err)
}

func (m *orders) reap() {
	_, err := m.s.Reap(m.ctx())
	m.ok(err)
}

// drop loses the connection. Of the reports on their way, the first ones may still arrive, their answers lost.
func (m *orders) drop() {
	lost := m.n.disconnect()
	m.newSession()

	if len(lost) > 0 {
		m.late = append(m.late, lost[:evenly(len(lost)+1).Draw(m.rt, "still arrive")]...)
	}
}

// push is nodeapi's session.push.
func (m *orders) push() {
	if !m.n.open {
		return
	}

	p, err := m.s.NodePending(m.ctx(), m.node)
	m.ok(err)

	for _, o := range p.Offers {
		if !m.offered[o.DispatchID] {
			m.offered[o.DispatchID] = true
			m.n.in = append(m.n.in, toNode{offer: o.DispatchID})
		}
	}

	for _, s := range p.Stops {
		if !m.stopped[s.DispatchID] {
			m.stopped[s.DispatchID] = true
			m.n.in = append(m.n.in, toNode{stop: s.DispatchID})
		}
	}
}

// hello is the HTTP call and its answer; what the node does with the answer are steps of their own.
func (m *orders) hello() {
	held := make([]heldDispatch, 0, len(m.n.held))
	ids := []string{}

	var claims []Claim

	for _, h := range m.n.held {
		held, ids = append(held, *h), append(ids, h.id)

		if h.state == heldAccepted && h.epoch > 0 {
			claims = append(claims, Claim{DispatchID: h.id, Epoch: h.epoch})
		}
	}

	c, err := m.s.NodeConnect(m.ctx(), m.node, Hello{
		WorktreeRoot: "/srv/wt", Runtimes: []RuntimeInfo{{Runtime: "claude", Path: "/usr/local/bin/claude"}},
		ListsHeld: true, Held: ids,
	}, claims)
	m.ok(err)

	for _, d := range c.Dispositions {
		m.seen["told: "+string(d.Kind)]++

		h := held[slices.IndexFunc(held, func(h heldDispatch) bool { return h.id == d.DispatchID })]
		m.n.todo = append(m.n.todo, m.n.dispose(d.Kind, h, m.n.queued(h.id, sendReattach, h.epoch))...)
	}

	m.n.todo = append(m.n.todo, nodeStep{"open the socket", m.n.openSession})
}

func (m *orders) nodeGoesOn() {
	next := m.n.todo[0]
	m.n.todo = m.n.todo[1:]
	next.do()
}

func (m *orders) takeNext() {
	r := m.n.out[0]
	m.n.out = m.n.out[1:]

	if a := m.deliver(r); a != nil {
		m.n.in = append(m.n.in, toNode{ack: a})
	}
}

// finish is a worker calling finish. Rule 2 is on its result from here.
func (m *orders) finish(id string, w *workerProcess) {
	w.said = "the work of " + id

	if DispatchStatus(m.text("dispatches", id, "status")).settled() {
		m.seen["finished result: its dispatch had ended"]++

		return
	}

	m.said[id] = w.said
}

// olderReport is a report of a Dispatch under an epoch before its own and an id of its own.
func (m *orders) olderReport() {
	id := m.drawID("dispatches")

	epoch := m.epoch(id)
	if epoch == 0 {
		return
	}

	m.strayReport(id, evenly(epoch).Draw(m.rt, "epoch"))
}

func (m *orders) ended() []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(m.was["dispatches"])), func(id string) bool {
		return !DispatchStatus(m.text("dispatches", id, "status")).settled()
	})
}

// endedReport is a report that comes, for the first time and under the current epoch, after the control plane ended the
// Dispatch itself, as of a node back after the hour: rule 3 is on what it does.
func (m *orders) endedReport() {
	id := one(m.rt, m.ended(), "ended")
	m.strayReport(id, m.epoch(id))
}

func (m *orders) strayReport(id string, epoch int) {
	m.deliver(report{
		id: m.newID("stray"), dispatch: id, epoch: epoch,
		kind: one(m.rt, []reportKind{
			sendFinished, sendStarted, sendBeat, sendExited, sendStopped, sendReattach, sendAccept,
		}, "kind"),
		outcome: Outcome{Result: Result{Summary: "said too late"}},
	})
}

// call makes the call nodeapi makes of a report.
func (m *orders) call(r report) (ack, error) {
	c := NodeCall{NodeID: m.node, DispatchID: r.dispatch, Epoch: r.epoch, RequestID: r.id, ConfirmsExits: true}
	a := ack{id: r.id, kind: r.kind, dispatch: r.dispatch}
	process := "pid of " + r.dispatch

	var (
		acc  Accepted
		beat Beat
		err  error
	)

	switch r.kind {
	case sendAccept:
		acc, err = m.s.AcceptDispatch(m.ctx(), c)
	case sendReattach:
		acc, err = m.s.ReattachDispatch(m.ctx(), c, process)
	case sendStarted:
		err = m.s.ReportStarted(m.ctx(), c, process, "session of "+r.dispatch)
	case sendBeat:
		beat, err = m.s.Heartbeat(m.ctx(), c)
	case sendFinished:
		err = m.s.ReportFinished(m.ctx(), c, r.outcome)
	case sendExited:
		err = m.s.ReportExited(m.ctx(), c)
	case sendStopped:
		err = m.s.ReportStopped(m.ctx(), c)
	default:
		m.rt.Fatalf("no call for %s", r)
	}

	a.epoch, a.stop = acc.Epoch, beat.StopRequested

	return a, err
}

// deliver is the control plane taking a message, with rules 4 and 5 on it. It returns the answer.
func (m *orders) deliver(r report) *ack {
	m.rt.Logf("          %s", r)

	switch r.kind {
	case sendNodeAlive:
		m.ok(m.s.NodeHeartbeat(m.ctx(), m.node))

		return nil
	case sendItems:
		m.loops(r.dispatch)

		return nil
	default:
	}

	before, epoch := m.was, m.epoch(r.dispatch)
	first := slices.IndexFunc(m.taken, func(t takenReport) bool { return t.id == r.id })

	a, err := m.call(r)
	a.rejected = m.refused(err)
	after := m.read()

	said := "taken: "
	if a.rejected {
		said = "refused: "
		m.rt.Logf("          refused: %v", err)
	}

	m.seen[said+string(r.kind)]++

	if a.rejected {
		m.unchanged(before, after, "a refused report")
	}

	again := r.epoch == epoch-1 && m.tookReattach(r)

	if r.epoch < epoch {
		m.seen["older epoch: "+string(r.kind)]++

		if again {
			m.reattachedAgain(before, after, r.dispatch)
		} else {
			m.unchanged(before, after, "rule 4: a report from an older epoch")
		}
	}

	if first >= 0 {
		m.seen["repeated: "+string(r.kind)]++

		if !again {
			m.unchanged(before, after, "rule 5: a report sent twice")
		}

		// A reattach that is no longer true is refused instead (ReattachDispatch), and changed nothing, as seen above.
		refused := r.kind == sendReattach && a.rejected
		if !refused && a != m.taken[first].answered {
			m.rt.Fatalf("rule 5: %s was answered %+v, and now %+v (%v)", r, m.taken[first].answered, a, err)
		}
	}

	if first < 0 && !a.rejected {
		m.taken = append(m.taken, takenReport{report: r, answered: a})
	}

	return &a
}

// tookReattach is whether r is a reattach the control plane took before, under whatever report id.
func (m *orders) tookReattach(r report) bool {
	return r.kind == sendReattach && slices.ContainsFunc(m.taken, func(t takenReport) bool {
		return t.kind == sendReattach && t.dispatch == r.dispatch && t.epoch == r.epoch
	})
}

// loops is the transcript of a worker that fails the same way again and again, which the control plane stops
// (loopguard.go).
func (m *orders) loops(id string) {
	batch := make([]Item, 0, 2*StalledErrors)

	for range StalledErrors {
		call := fmt.Sprintf("call_%d", m.items)
		batch = append(batch,
			Item{Seq: m.items + 1, Kind: ItemToolCall, CallID: call, Tool: "Bash", Input: json.RawMessage(`{"command":"make"}`)},
			Item{Seq: m.items + 2, Kind: ItemToolResult, CallID: call, Text: "no rule", Failed: true})
		m.items += 2
	}

	_, err := m.s.AddItems(m.ctx(), m.node, id, batch)
	m.looped[id] = m.looped[id] || !m.refused(err)
}

// state is every row of the tables the rules are on, by table and id.
type state map[string]map[string]map[string]any

var ordersTables = []string{"runs", "tasks", "dispatches", "conversations", "events"}

func (m *orders) read() state {
	out := state{}

	for _, table := range ordersTables {
		rows, err := m.db.QueryContext(m.ctx(), "SELECT * FROM "+table) //nolint:gosec // a name of ordersTables
		m.ok(err)

		out[table] = m.rows(rows)
	}

	return out
}

func (m *orders) rows(rows *sql.Rows) map[string]map[string]any {
	defer func() { _ = rows.Close() }()

	columns, err := rows.Columns()
	m.ok(err)

	out := map[string]map[string]any{}

	for rows.Next() {
		values, into := make([]any, len(columns)), make([]any, len(columns))
		for i := range values {
			into[i] = &values[i]
		}

		m.ok(rows.Scan(into...))

		row := map[string]any{}
		for i, c := range columns {
			row[c] = values[i]
		}

		key := row["id"]
		if key == nil {
			key = row["seq"]
		}

		out[fmt.Sprint(key)] = row
	}

	m.ok(rows.Err())

	return out
}

func (s state) text(table, id, column string) string {
	v, _ := s[table][id][column].(string)

	return v
}

func (m *orders) text(table, id, column string) string { return m.was.text(table, id, column) }

func (m *orders) epoch(dispatch string) int {
	v, _ := m.was["dispatches"][dispatch]["epoch"].(int64)

	return int(v)
}

func (m *orders) unchanged(before, after state, what string) {
	m.rt.Helper()

	if diff := difference(before, after); len(diff) > 0 {
		m.rt.Fatalf("%s changed:\n  %s", what, strings.Join(diff, "\n  "))
	}
}

// reattachedAgain is what a reattach sent again may change (reattachTaken, issue #1546): the lease, and, when that ran
// out once more, the Dispatch runs again. It makes no epoch.
func (m *orders) reattachedAgain(before, after state, id string) {
	m.rt.Helper()

	if b, a := before["dispatches"][id]["epoch"], after["dispatches"][id]["epoch"]; a != b {
		m.rt.Fatalf("rules 4 and 5: a reattach sent again moved the epoch of %s from %v to %v", id, b, a)
	}

	if DispatchStatus(before.text("dispatches", id, "status")) == DispatchUnknown {
		return
	}

	diff := slices.DeleteFunc(difference(before, after), func(line string) bool {
		return strings.HasPrefix(line, "dispatches "+id+" lease_expires_at:") ||
			strings.HasPrefix(line, "dispatches "+id+" updated_at:")
	})
	if len(diff) > 0 {
		m.rt.Fatalf("rules 4 and 5: a reattach sent again changed more than the lease:\n  %s", strings.Join(diff, "\n  "))
	}
}

// difference lists the columns that differ, a line each.
func difference(before, after state) []string {
	var out []string

	for _, table := range ordersTables {
		if reflect.DeepEqual(before[table], after[table]) {
			continue
		}

		ids := maps.Clone(before[table])
		maps.Copy(ids, after[table])

		for _, id := range slices.Sorted(maps.Keys(ids)) {
			b, a := before[table][id], after[table][id]
			for _, column := range slices.Sorted(maps.Keys(ids[id])) {
				if b == nil || a == nil || b[column] != a[column] {
					out = append(out, fmt.Sprintf("%s %s %s: %v, then %v", table, id, column, b[column], a[column]))
				}
			}
		}
	}

	return out
}

// check is rules 1 to 3 on what the last step did.
func (m *orders) check() {
	m.rt.Helper()

	prev := m.was
	m.was = m.read()
	live := map[string]string{}

	for _, id := range slices.Sorted(maps.Keys(m.was["dispatches"])) {
		st := DispatchStatus(m.text("dispatches", id, "status"))

		if string(st) != prev.text("dispatches", id, "status") {
			m.rt.Logf("          %s is %s", id, st)
		}

		was := prev.text("dispatches", id, "status")
		m.final(prev, "dispatches", id, was != "" && DispatchStatus(was).settled(),
			"status", "epoch", "failure_class", "result", "resets_at", "settled_at", "started_at", "stalled_reason")

		if st.settled() {
			if said, ok := m.said[id]; ok {
				delete(m.said, id)
				m.judge(id, said)
			}

			continue
		}

		m.seen["dispatch was: "+string(st)]++

		task := m.text("dispatches", id, "task_id")
		if other := live[task]; other != "" {
			m.rt.Fatalf("rule 1: task %s has two dispatches that have not ended, %s and %s", task, other, id)
		}

		live[task] = id
	}

	for _, id := range slices.Sorted(maps.Keys(m.was["tasks"])) {
		if was, is := prev.text("tasks", id, "status"), m.text("tasks", id, "status"); was != is {
			m.rt.Logf("          %s is %s %s", id, is, m.text("tasks", id, "blocked_reason"))
		}

		// No step reopens a Task or sends it a follow-up.
		m.final(prev, "tasks", id, TaskStatus(prev.text("tasks", id, "status")).terminal(),
			"status", "result", "failure_count", "finished_at")
	}

	for id := range m.was["runs"] {
		st := RunStatus(prev.text("runs", id, "status"))
		m.final(prev, "runs", id, st == RunFinished || st == RunCanceled, "status", "finished_at")
	}
}

// final is rule 3 on a row that had ended.
func (m *orders) final(prev state, table, id string, ended bool, columns ...string) {
	m.rt.Helper()

	if !ended {
		return
	}

	for _, c := range columns {
		if b, a := prev[table][id][c], m.was[table][id][c]; b != a {
			m.rt.Fatalf("rule 3: %s %s had ended, and its %s went from %v to %v", table, id, c, b, a)
		}
	}
}

// judge is rule 2 on a Dispatch that just ended and whose worker had finished.
func (m *orders) judge(id, said string) {
	m.rt.Helper()

	d, task := m.was["dispatches"][id], m.text("dispatches", id, "task_id")
	st := DispatchStatus(m.text("dispatches", id, "status"))
	taskIs := TaskStatus(m.text("tasks", task, "status"))

	var result Result
	if raw := m.text("dispatches", id, "result"); raw != "" {
		m.ok(json.Unmarshal([]byte(raw), &result))
	}

	why := strings.TrimSpace(result.Summary)
	outcome := ""

	canceled := m.was["tasks"][task]["cancel_requested_at"] != nil

	switch {
	case canceled && taskIs == TaskCanceled:
		outcome = "task canceled"
	case canceled: // it ends canceled, whatever its worker said
	case st == DispatchSucceeded && result.Summary == said && m.text("tasks", task, "result") == said:
		outcome = "recorded"
	case st == DispatchFailed && why != "" && taskIs == TaskReady:
		outcome = "task runs again"

		m.again = append(m.again, id)
	case st == DispatchFailed && why != "" && taskIs == TaskFailed && m.outOfTries(task):
		outcome = "task out of tries"
	}

	if outcome == "" {
		m.rt.Fatalf("rule 2: the worker of %s finished, and it ended %s (%v: %q) with its task %s %s", id, st,
			d["failure_class"], result.Summary, taskIs, m.text("tasks", task, "blocked_reason"))
	}

	m.seen["finished result: "+outcome]++
	m.rt.Logf("          the finished result of %s: %s %s", id, outcome, why)
}

// outOfTries is whether a failed Task says why and reached one of its two limits: BreakerFailures counted failures, or
// StalledAttempts Dispatches in a row without a successful tool call.
func (m *orders) outOfTries(task string) bool {
	why := m.text("tasks", task, "result")

	if n, _ := m.was["tasks"][task]["failure_count"].(int64); n >= BreakerFailures {
		return strings.Contains(why, fmt.Sprintf("%d failed attempts", n))
	}

	attempts := slices.DeleteFunc(slices.Sorted(maps.Keys(m.was["dispatches"])), func(id string) bool {
		return m.text("dispatches", id, "task_id") != task
	})
	if len(attempts) < StalledAttempts {
		return false
	}

	for _, id := range attempts[len(attempts)-StalledAttempts:] {
		if !m.looped[id] || m.text("dispatches", id, "status") != string(DispatchFailed) {
			return false
		}
	}

	return strings.Contains(why, fmt.Sprintf("%d attempts without a successful tool call", StalledAttempts))
}

// quiesce is the second half of rule 2: with a node that stays in contact and nobody stepping in, every finished result
// is recorded or its Task runs again. Everything on its way arrives first; then the longest wait, UnknownTimeout,
// passes with the node's beats and the reaper's passes.
func (m *orders) quiesce() {
	m.settleAll()

	end := m.clock.now.Add(LeaseDuration + StopTimeout + UnknownTimeout + 5*time.Minute)
	for len(m.said) > 0 && m.clock.now.Before(end) {
		m.clock.now = m.clock.now.Add(time.Minute)
		m.seen["waited a minute for a finished result"]++

		if m.n.open {
			m.n.beat()
		}

		m.settleAll()
		m.reap()
		m.check()
	}

	for _, id := range slices.Sorted(maps.Keys(m.said)) {
		m.rt.Fatalf("rule 2: the worker of %s finished, and with its node in contact for over an hour it is still %s, "+
			"its task %s %s: nothing ends it while the connection holds", id, m.text("dispatches", id, "status"),
			m.text("tasks", m.text("dispatches", id, "task_id"), "status"),
			m.text("tasks", m.text("dispatches", id, "task_id"), "blocked_reason"))
	}

	m.runAgain()
}

// settleAll lets everything that is on its way arrive, and the workers that ended be reported.
func (m *orders) settleAll() {
	quiet := []string{
		"the node goes on", "the node takes a message", "the control plane takes a message", "a late report arrives",
		"a worker is launched", "a worker says it started", "the node reads the exit", "a worker's process exits",
		"the node says hello",
	}

	for range 1000 {
		m.push()

		steps := m.steps()
		i := slices.IndexFunc(steps, func(s orderStep) bool {
			return slices.Contains(quiet, strings.SplitN(s.name, ":", 2)[0]) && !strings.HasSuffix(s.name, "nothing said")
		})

		if i < 0 {
			return
		}

		m.rt.Logf("%s  then %s", m.clock.now.Format("15:04:05"), steps[i].name)
		steps[i].do()
		m.check()
	}

	m.rt.Fatalf("what is on its way never ends")
}

// runAgain checks that a Task given back to run again is: it gets another Dispatch once its back-off is over.
func (m *orders) runAgain() {
	if len(m.again) == 0 {
		return
	}

	m.clock.now = m.clock.now.Add(BackoffMax)
	m.hello()
	_, err := m.s.Schedule(m.ctx())
	m.ok(err)
	m.check()

	for _, id := range m.again {
		task := m.text("dispatches", id, "task_id")
		last, err := m.s.LatestDispatch(m.ctx(), task)
		m.ok(err)

		if last.ID == id && !TaskStatus(m.text("tasks", task, "status")).terminal() {
			m.rt.Fatalf("rule 2: %s was to run again after %s, and did not: %s", task, id,
				m.text("tasks", task, "waiting_reason"))
		}
	}
}

func (m *orders) countEnds() {
	for _, table := range []string{"dispatches", "tasks", "runs"} {
		for id := range m.was[table] {
			m.seen[strings.TrimSuffix(strings.Replace(table, "dispatches", "dispatch", 1), "s")+" ended: "+
				m.text(table, id, "status")]++
		}
	}
}
