package orchestration

import (
	"fmt"
	"slices"
)

// The node of TestGeneratedOrdersOfRunTaskAndDispatchEvents. The control plane may not import the node's code
// (.golangci.yml, controlplane_tree), so this stands in for it: what internal/node/daemon and internal/node/statedb do
// with a Dispatch, cut where they cut it, with one transaction of the node's database at most in each step. A change
// of those steps there is to be made here too.

// reportKind is the kind of a message the node sends (internal/shared/nodeproto).
type reportKind string

const (
	sendAccept    reportKind = "accept"
	sendStarted   reportKind = "started"
	sendBeat      reportKind = "heartbeat"
	sendReattach  reportKind = "reattach"
	sendFinished  reportKind = "finished"
	sendExited    reportKind = "exited"
	sendStopped   reportKind = "stopped"
	sendItems     reportKind = "items"
	sendNodeAlive reportKind = "node alive"
)

// report is one message to the control plane; its id is the request id of the call it makes.
type report struct {
	id       string
	kind     reportKind
	dispatch string
	epoch    int
	outcome  Outcome
}

func (r report) String() string {
	return fmt.Sprintf("%s of %s at epoch %d (%s)", r.kind, r.dispatch, r.epoch, r.id)
}

// final reports whether r ends its Dispatch (statedb finalKinds).
func (r report) final() bool {
	return r.kind == sendFinished || r.kind == sendExited || r.kind == sendStopped
}

// toNode is one message to the node: an offer, a stop, or the answer to a report.
type toNode struct {
	offer, stop string
	ack         *ack
}

type ack struct {
	id       string
	kind     reportKind
	dispatch string
	rejected bool
	epoch    int  // an accept's or a reattach's
	stop     bool // a heartbeat's
}

type heldState string

const (
	heldOffered  heldState = "offered"
	heldAccepted heldState = "accepted"
	heldEnded    heldState = "ended"
)

// heldDispatch is a row of the node's database (statedb.Dispatch).
type heldDispatch struct {
	id          string
	state       heldState
	epoch       int
	startQueued bool
}

// workerProcess is a worker on the machine: it outlives the node's daemon.
type workerProcess struct {
	// said is the result of its finish call, "" before it.
	said string
	// failed says its turn ended with an error instead.
	failed bool
	exited bool
}

// orderNode is the node. What a restart of its daemon loses is in daemonMemory.
type orderNode struct {
	newID func() string

	held    []*heldDispatch
	outbox  []report
	workers map[string]*workerProcess

	daemonMemory
}

type daemonMemory struct {
	// todo is what is left of the message or the hello the daemon works on, a step each: its one reader takes no
	// other message before (daemon.loop).
	todo []nodeStep
	// known are the Dispatches this daemon runs, starting those whose worker is being launched, and stopping those
	// it was asked to stop.
	known, starting, stopping map[string]bool

	// open says there is a socket; out and in are what is on its way on it, in order.
	open bool
	out  []report
	in   []toNode
}

type nodeStep struct {
	name string
	do   func()
}

func newOrderNode(newID func() string) *orderNode {
	n := &orderNode{newID: newID, workers: map[string]*workerProcess{}}
	n.restart()

	return n
}

// restart is the daemon stopping and starting again: its database and the workers stay.
func (n *orderNode) restart() {
	n.daemonMemory = daemonMemory{known: map[string]bool{}, starting: map[string]bool{}, stopping: map[string]bool{}}
}

// disconnect loses the socket with what is on its way, and returns the reports that were. The message the daemon
// works on is still finished.
func (n *orderNode) disconnect() []report {
	lost := n.out
	n.open, n.out, n.in = false, nil, nil

	return lost
}

func (n *orderNode) get(id string) *heldDispatch {
	for _, h := range n.held {
		if h.id == id {
			return h
		}
	}

	return nil
}

func (n *orderNode) remove(id string) {
	n.held = slices.DeleteFunc(n.held, func(h *heldDispatch) bool { return h.id == id })
}

func (n *orderNode) done(reportID string) {
	n.outbox = slices.DeleteFunc(n.outbox, func(r report) bool { return r.id == reportID })
}

func (n *orderNode) send(r report) {
	if n.open {
		n.out = append(n.out, r)
	}
}

func (n *orderNode) queued(dispatch string, kind reportKind, epoch int) bool {
	return slices.ContainsFunc(n.outbox, func(r report) bool {
		return r.dispatch == dispatch && r.kind == kind && r.epoch >= epoch
	})
}

// sendDurable is daemon.sendDurable: a final report waits behind its Dispatch's start (issue #1444) and its reattach
// (issue #3103).
func (n *orderNode) sendDurable(r report) {
	if !r.final() || (!n.queued(r.dispatch, sendStarted, 0) && !n.reattachPending(r.dispatch)) {
		n.send(r)
	}
}

// reattachPending is statedb.ReattachPending.
func (n *orderNode) reattachPending(id string) bool {
	h := n.get(id)

	return slices.ContainsFunc(n.outbox, func(r report) bool {
		return r.dispatch == id && r.kind == sendReattach && (h == nil || r.epoch >= h.epoch)
	})
}

func (n *orderNode) forget(id string) {
	delete(n.known, id)
	delete(n.stopping, id)
}

// release is Runner.Release: the worker is killed and nothing of it is reported.
func (n *orderNode) release(id string) {
	delete(n.starting, id)
	delete(n.workers, id)
	n.forget(id)
}

// receive takes the next message (daemon.handle).
func (n *orderNode) receive() {
	m := n.in[0]
	n.in = n.in[1:]

	switch {
	case m.offer != "":
		// statedb.AddOffer
		if n.get(m.offer) == nil {
			n.held = append(n.held, &heldDispatch{id: m.offer, state: heldOffered})
			r := report{id: n.newID(), kind: sendAccept, dispatch: m.offer}
			n.outbox = append(n.outbox, r)
			n.send(r)
		}
	case m.stop != "":
		n.stop(m.stop)
	default:
		n.acked(*m.ack)
	}
}

// stop is daemon.stop and Supervisor.Stop: it keeps a later start from running, and does nothing to a worker that this
// daemon has not adopted.
func (n *orderNode) stop(id string) {
	if n.workers[id] == nil || n.known[id] {
		n.stopping[id] = true
	}
}

// acked is daemon.acked.
func (n *orderNode) acked(a ack) {
	if a.kind == sendBeat {
		if a.rejected {
			n.disconnect() // errLeaseRefused ends the session; the daemon says hello again

			return
		}

		if a.stop {
			n.stop(a.dispatch)
		}

		return
	}

	if !slices.ContainsFunc(n.outbox, func(r report) bool { return r.id == a.id }) {
		return // already handled
	}

	done := nodeStep{"settle the report", func() { n.done(a.id) }}

	switch {
	case a.kind == sendStarted:
		n.todo = []nodeStep{{done.name, func() {
			n.done(a.id)
			// daemon.release
			for _, r := range n.outbox {
				if r.dispatch == a.dispatch && r.final() {
					n.sendDurable(r)
				}
			}
		}}}
	case (a.kind == sendAccept || a.kind == sendReattach) && !a.rejected:
		n.todo = []nodeStep{{"take the epoch", func() { n.accepted(a) }}, done}
	default:
		// A final report was answered, or an accept or a reattach refused.
		settle := done
		if a.kind == sendReattach {
			settle = nodeStep{done.name, func() {
				n.done(a.id)
				// daemon.releaseFinal
				for _, r := range n.outbox {
					if r.dispatch == a.dispatch && r.final() {
						n.sendDurable(r)
					}
				}
			}}
		}

		n.todo = []nodeStep{{"forget the dispatch", func() {
			if !(report{kind: a.kind}).final() {
				n.release(a.dispatch)
			}

			n.forget(a.dispatch)
			n.remove(a.dispatch)
		}}, settle}
	}
}

// accepted is statedb.Accept and what daemon.applied does after it.
func (n *orderNode) accepted(a ack) {
	h := n.get(a.dispatch)
	if h == nil {
		return
	}

	h.epoch = a.epoch

	if h.state == heldEnded {
		n.requeueFinal(h)

		return
	}

	h.state = heldAccepted

	if a.kind == sendAccept && !n.known[h.id] {
		n.known[h.id] = true
		n.starting[h.id] = true
	}
}

// requeueFinal is statedb.requeueFinal: the final report of a worker that ended before the answer came goes at the
// new epoch under a new id (issue #1497).
func (n *orderNode) requeueFinal(h *heldDispatch) {
	for _, r := range slices.Clone(n.outbox) {
		if r.dispatch != h.id || !r.final() || r.epoch >= h.epoch {
			continue
		}

		n.done(r.id)
		r.id, r.epoch = fmt.Sprintf("%s.e%d", r.id, h.epoch), h.epoch
		n.outbox = append(n.outbox, r)
		n.sendDurable(r)
	}
}

// dispose is daemon.dispose of one Dispatch held when the hello was said, and the session that opens after the last.
func (n *orderNode) dispose(kind DispositionKind, h heldDispatch, reattaching bool) []nodeStep {
	adopt := nodeStep{"adopt " + h.id, func() { n.known[h.id] = true }}

	switch kind {
	case DispositionRelease:
		return []nodeStep{{"release " + h.id, func() { n.release(h.id); n.remove(h.id) }}}
	case DispositionReattach:
		if reattaching {
			return []nodeStep{adopt}
		}

		return []nodeStep{{"queue a reattach of " + h.id, func() {
			n.outbox = append(n.outbox, report{id: n.newID(), kind: sendReattach, dispatch: h.id, epoch: h.epoch})
		}}, adopt}
	default:
		return []nodeStep{adopt}
	}
}

// openSession is daemon.openOut: the outbox is sent again in order.
func (n *orderNode) openSession() {
	n.open = true

	starting := map[string]bool{}
	reattaching := map[string]bool{}

	// staleDispatchReport
	stale := func(r report) bool {
		h := n.get(r.dispatch)

		return (h == nil && (r.kind == sendAccept || r.kind == sendReattach)) ||
			(h != nil && r.kind == sendReattach && r.epoch < h.epoch)
	}

	for _, r := range n.outbox {
		if r.kind == sendReattach && !stale(r) {
			reattaching[r.dispatch] = true
		}
	}

	for _, r := range slices.Clone(n.outbox) {
		if stale(r) {
			n.done(r.id)

			continue
		}

		if (starting[r.dispatch] || reattaching[r.dispatch]) && r.final() {
			continue
		}

		starting[r.dispatch] = starting[r.dispatch] || r.kind == sendStarted
		n.send(r)
	}
}

// beat is daemon.renewLeases, after the node's own heartbeat.
func (n *orderNode) beat() {
	n.send(report{id: n.newID(), kind: sendNodeAlive})

	for _, h := range n.held {
		if h.state == heldAccepted && !n.queued(h.id, sendReattach, h.epoch) {
			n.send(report{id: n.newID(), kind: sendBeat, dispatch: h.id, epoch: h.epoch})
		}
	}
}

// launch ends the launch of a worker: it runs, or, canceled by a stop, it never did (daemon.startAccepted).
func (n *orderNode) launch(id string) {
	delete(n.starting, id)

	if n.stopping[id] {
		n.end(id, sendStopped, Outcome{})

		return
	}

	n.workers[id] = &workerProcess{}
}

// started is the CLI saying it runs (Worker.Started, statedb.Start).
func (n *orderNode) started(id string) {
	n.get(id).startQueued = true
	r := report{id: n.newID(), kind: sendStarted, dispatch: id, epoch: n.get(id).epoch}
	n.outbox = append(n.outbox, r)
	n.send(r)
}

// ended is Supervisor.ended, for a worker whose exit the daemon read. One that left no process to adopt never started.
func (n *orderNode) ended(id string) {
	w := n.workers[id]

	switch {
	case n.stopping[id]:
		n.end(id, sendStopped, Outcome{})
	case w == nil || !n.get(id).startQueued:
		n.end(id, sendFinished, Outcome{Class: FailureStartFailed, Result: Result{Summary: "the worker did not start"}})
	case w.said != "":
		n.end(id, sendFinished, Outcome{Result: Result{Summary: w.said}})
	case w.failed:
		n.end(id, sendFinished, Outcome{Class: FailureWorkerError, Result: Result{Summary: "the turn failed"}})
	default:
		n.end(id, sendExited, Outcome{})
	}
}

// end is statedb.End: the final report takes the epoch held as the worker ends.
func (n *orderNode) end(id string, kind reportKind, o Outcome) {
	delete(n.workers, id)

	h := n.get(id)
	h.state = heldEnded
	r := report{id: n.newID(), kind: kind, dispatch: id, epoch: h.epoch, outcome: o}
	n.outbox = append(n.outbox, r)
	n.sendDurable(r)
}
