package orchestration

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// The hand-over of a silent node's work (issue #2929), behind the switch silent_handover. The control plane says with
// each lease beat whether the node may release that Dispatch's worker after 15 minutes without an answer, and ends
// such a Dispatch itself once the node was silent for SilentHandoverAfter. Neither proves that the worker stopped.

// silentNodes is what this control-plane process knows of silent nodes. It is kept in memory only: after a restart
// every node counts as heard at the start, and no node has stated anything yet.
type silentNodes struct {
	on bool
	// mono is the time since this process's start on the monotonic clock, which a step of the wall clock does not
	// move.
	mono func() time.Duration

	// computing lets one computation of the answers run at a time.
	computing sync.Mutex

	mu    sync.Mutex
	heard map[string]time.Duration
	// answers are the Dispatches a silent node may release, by id.
	answers map[string]releaseAnswer
	// stated are the epochs at which a node's last lease beat of a Dispatch said that it keeps the permission.
	stated map[string]int
	// changing counts, by Dispatch or Run, the transactions under way that withdraw its answers; changed are those
	// withdrawn since the running computation began, nil when none runs.
	changing map[string]int
	changed  map[string]bool
	// holding says the last pass found SilentNodesHold silent nodes, told that its notice is committed, and heldUntil
	// when a pass last found the hold over.
	holding, told bool
	heldUntil     time.Duration
}

// releaseAnswer permits the release of a Dispatch at its epoch; at is when its computation began.
type releaseAnswer struct {
	epoch int
	run   string
	at    time.Duration
}

func newSilentNodes(clock platform.Clock) *silentNodes {
	start := clock.Now()

	return &silentNodes{
		mono:  func() time.Duration { return clock.Now().Sub(start) },
		heard: map[string]time.Duration{}, answers: map[string]releaseAnswer{}, stated: map[string]int{},
		changing: map[string]int{},
	}
}

// hear records a contact of the node. It is called before the call takes the writer, so a pass that has the writer
// sees it.
func (m *silentNodes) hear(nodeID string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.heard[nodeID] = m.mono()
}

// silence is how long the node was silent: since its last contact, or this process's start.
func (m *silentNodes) silence(nodeID string) time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.mono() - m.heard[nodeID]
}

// due reports whether the node was silent for SilentHandoverAfter, counted anew from the end of the last hold.
func (m *silentNodes) due(nodeID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	return !m.holding && m.mono()-max(m.heard[nodeID], m.heldUntil) >= SilentHandoverAfter
}

// answer is what a lease beat of the Dispatch at the epoch is told.
func (m *silentNodes) answer(dispatchID string, epoch int) string {
	if !m.on {
		return nodeproto.SilentReleaseOff
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.permits(dispatchID, epoch) {
		return nodeproto.SilentReleasePermitted
	}

	return ""
}

func (m *silentNodes) permits(dispatchID string, epoch int) bool {
	a, ok := m.answers[dispatchID]

	return ok && a.epoch == epoch && m.mono()-a.at <= ReleasePermissionMaxAge
}

// state records what a committed lease beat said the node keeps. A beat whose answer permitted nothing counts for
// nothing, as the node drops what it kept once that answer arrives.
func (m *silentNodes) state(call NodeCall, said string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if call.ReleasePermitted && said == nodeproto.SilentReleasePermitted {
		m.stated[call.DispatchID] = call.Epoch
	} else {
		delete(m.stated, call.DispatchID)
	}
}

// releasable reports whether the node stated the Dispatch releasable at its epoch and the last computation, no older
// than ReleasePermissionMaxAge, still permits it.
func (m *silentNodes) releasable(dispatchID string, epoch int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	stated, ok := m.stated[dispatchID]

	return ok && stated == epoch && m.permits(dispatchID, epoch)
}

// withdraw drops the answers of a Dispatch, or of every Dispatch of a Run, and gives them none until done is called
// once the transaction that withdraws them ended. A computation that began before that keeps none of them either.
func (m *silentNodes) withdraw(id string) (done func()) {
	change := func(by int) {
		m.mu.Lock()
		defer m.mu.Unlock()

		if m.changing[id] += by; m.changing[id] == 0 {
			delete(m.changing, id)
		}

		if m.changed != nil {
			m.changed[id] = true
		}

		for dispatchID, a := range m.answers {
			if dispatchID == id || a.run == id {
				delete(m.answers, dispatchID)
			}
		}
	}

	change(1)

	return func() { change(-1) }
}

func (m *silentNodes) begin() time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.changed = map[string]bool{}

	return m.mono()
}

// keep ends a computation: its answers replace the ones before, but for what was withdrawn meanwhile. The statements
// about Dispatches that settled go, when unsettled lists those that did not.
func (m *silentNodes) keep(answers map[string]releaseAnswer, unsettled map[string]bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	withdrawn := func(id string) bool { return m.changed[id] || m.changing[id] > 0 }

	for dispatchID, a := range answers {
		if withdrawn(dispatchID) || withdrawn(a.run) {
			delete(answers, dispatchID)
		}
	}

	m.answers, m.changed = answers, nil

	if unsettled != nil {
		maps.DeleteFunc(m.stated, func(id string, _ int) bool { return !unsettled[id] })
	}
}

// hold records whether a pass found the hold, and returns whether its notice is still to be written.
func (m *silentNodes) hold(now bool) (tell bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.holding && !now {
		m.heldUntil, m.told = m.mono(), false
	}

	m.holding = now

	return now && !m.told
}

func (m *silentNodes) holdTold() {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.told = true
}

// PermitReleasesLoop runs PermitReleases every ReleasePermissionEvery until ctx ends. A pass that failed permits
// nothing until the next one.
func (s *Service) PermitReleasesLoop(ctx context.Context, logger *slog.Logger) {
	if !s.silent.on {
		return
	}

	tick := time.NewTicker(ReleasePermissionEvery)
	defer tick.Stop()

	for {
		if err := loopErr(ctx, s.PermitReleases(ctx)); err != nil {
			logger.WarnContext(ctx, "could not compute which workers a silent node may release",
				slog.String("event", "orchestration.release_permissions_failed"), slog.String("error", err.Error()))
		}

		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// PermitReleases computes, on the read pool, which unsettled Dispatches' workers a silent node may release, for the
// beats and the reaper to read from memory.
func (s *Service) PermitReleases(ctx context.Context) error {
	if !s.silent.on {
		return nil
	}

	s.silent.computing.Lock()
	defer s.silent.computing.Unlock()

	at := s.silent.begin()
	answers, unsettled, err := s.releaseAnswers(ctx, at)
	s.silent.keep(answers, unsettled)

	if err != nil {
		return fmt.Errorf("computing the release permissions: %w", err)
	}

	return nil
}

// releaseAnswers are the permissions as they are now, and the Dispatches that have not settled; both nil when they
// cannot be read.
func (s *Service) releaseAnswers(ctx context.Context, at time.Duration) (
	answers map[string]releaseAnswer, unsettled map[string]bool, err error,
) {
	q, now := s.read(), s.clock.Now().UnixMilli()

	samples, err := readVPASamples(ctx, q, now)
	if err != nil {
		return nil, nil, err
	}

	p, err := loadParts(ctx, q, now, (*placement).loadNodes, loadVPA(samples))
	if err != nil {
		return nil, nil, err
	}

	work, err := q.UnsettledWork(ctx, store.UnsettledWorkParams{Statuses: activeDispatchStatuses()})
	if err != nil {
		return nil, nil, fmt.Errorf("listing the unsettled dispatches: %w", err)
	}

	answers, unsettled = map[string]releaseAnswer{}, map[string]bool{}

	for _, d := range work {
		unsettled[d.ID] = true

		why, err := p.whyStays(ctx, q, d)
		if err != nil {
			return nil, nil, err
		}

		if why == "" {
			answers[d.ID] = releaseAnswer{epoch: int(d.Epoch), run: d.Run.ID, at: at}
		}
	}

	return answers, unsettled, nil
}

// Why a Task on a silent node stays there, as the hand-over's notice says it.
const (
	stayOwnAccount = "its worker signs in to its model from the node"
	stayNamed      = "it names this node"
	stayRequest    = "a request of its worker to a service waits for an answer or was approved"
	stayNoOther    = "no other node in contact could run it"
	stayStopping   = "the stop of its worker is not confirmed"
	stayCanceled   = "it is being canceled"
	stayUnstated   = "the node had not said that it may release its worker"
)

// whyStays says why the Dispatch's work may not leave its node, "" when it may: the one test of the permission a beat
// carries and of the early ending. Another node is asked for by placement's own tests, whatever room it has now.
func (p *placement) whyStays(ctx context.Context, q *store.Queries, d store.UnsettledWorkRow) (string, error) {
	switch {
	case d.AccountRef != profilestore.GatewayAccountRef:
		return stayOwnAccount, nil
	case d.Task.NodeID.Valid:
		return stayNamed, nil
	case d.Requested == 1:
		return stayRequest, nil
	}

	r, err := resolve(ctx, q, d.Task)
	if unresolvable(err) {
		return stayNoOther, nil
	}

	if err != nil {
		return "", err
	}

	w := hostOf(d.Run, d.Task)
	w.left = map[string]bool{d.NodeID: true}
	r = p.sized(r, w)
	w = w.asking(r)

	if !slices.ContainsFunc(p.order, func(n *nodeLoad) bool { return p.couldEmpty(n, r.runtime, w) }) {
		return stayNoOther, nil
	}

	return "", nil
}

// silentPass is what a pass of the reaper found of silent nodes on the read pool, before it took the writer.
type silentPass struct {
	// tell says a hold began whose notice is not written yet, and told that this pass wrote it.
	tell, told bool
	// due are the nodes silent past the limit with a Dispatch their beats stated releasable.
	due     []string
	samples vpaSamples
}

func (p silentPass) work() bool { return p.tell || len(p.due) > 0 }

// silentWork finds what the silence of the nodes asks of this pass, and keeps the hold.
func (s *Service) silentWork(ctx context.Context, now int64) (silentPass, error) {
	var pass silentPass

	if !s.silent.on {
		return pass, nil
	}

	q := s.read()

	nodes, err := q.NodesWithWork(ctx, activeDispatchStatuses())
	if err != nil {
		return pass, fmt.Errorf("listing the nodes with work: %w", err)
	}

	pass.tell = s.silent.hold(len(s.holders(nodes, now)) >= SilentNodesHold)

	for _, n := range nodes {
		if !s.silent.due(n.ID) {
			continue
		}

		live, err := q.ListLiveDispatchesOfNode(ctx, n.ID)
		if err != nil {
			return pass, fmt.Errorf("listing the dispatches of node %s: %w", n.ID, err)
		}

		if slices.ContainsFunc(live, func(d store.Dispatch) bool {
			return DispatchStatus(d.Status) == DispatchUnknown && s.silent.releasable(d.ID, int(d.Epoch))
		}) {
			pass.due = append(pass.due, n.ID)
		}
	}

	if len(pass.due) > 0 {
		pass.samples, err = readVPASamples(ctx, q, now)
	}

	return pass, err
}

// holders are the silent nodes that count toward the hold: from one missed lease until SilentNodeHoldsFor after the
// last contact recorded, which a restart keeps, so that a node away for days holds up nothing.
func (s *Service) holders(nodes []store.NodesWithWorkRow, now int64) []store.NodesWithWorkRow {
	var out []store.NodesWithWorkRow

	for _, n := range nodes {
		if s.silent.silence(n.ID) >= LeaseDuration && n.LastSeenAt.Valid &&
			now-n.LastSeenAt.Int64 < SilentNodeHoldsFor.Milliseconds() {
			out = append(out, n)
		}
	}

	return out
}

// reapSilent does the pass's work with the writer, where everything is tested again.
func (s *Service) reapSilent(ctx context.Context, q *store.Queries, now int64, pass *silentPass, out *Reaped) error {
	if !pass.work() {
		return nil
	}

	nodes, err := q.NodesWithWork(ctx, activeDispatchStatuses())
	if err != nil {
		return fmt.Errorf("listing the nodes with work: %w", err)
	}

	holders := s.holders(nodes, now)
	if len(holders) >= SilentNodesHold {
		if !pass.tell {
			return nil
		}

		pass.told = true

		return tellHold(ctx, q, holders, out)
	}

	if len(pass.due) == 0 {
		return nil
	}

	p, err := loadParts(ctx, q, now, (*placement).loadNodes, loadVPA(pass.samples))
	if err != nil {
		return err
	}

	for _, n := range nodes {
		if slices.Contains(pass.due, n.ID) && s.silent.due(n.ID) {
			if err := s.handOver(ctx, q, now, p, n, out); err != nil {
				return err
			}
		}
	}

	return nil
}

// handOver ends the unknown Dispatches of a silent node that its beats stated releasable and whose work may leave it,
// and tells the chats of the Tasks that go on elsewhere.
func (s *Service) handOver(ctx context.Context, q *store.Queries, now int64, p *placement,
	node store.NodesWithWorkRow, out *Reaped,
) error {
	work, err := q.UnsettledWork(ctx, store.UnsettledWorkParams{NodeID: node.ID, Statuses: activeDispatchStatuses()})
	if err != nil {
		return fmt.Errorf("listing the unsettled dispatches of node %s: %w", node.ID, err)
	}

	told := chatNotices{}

	for _, d := range work {
		why, err := s.whyKept(ctx, q, p, d)
		if err != nil {
			return err
		}

		task := SilentTask{TaskID: d.Task.ID}

		if why != "" {
			task.Why = why
			n := told.of(d)
			n.Waiting = append(n.Waiting, task)

			continue
		}

		row, err := q.GetDispatch(ctx, d.ID)
		if err != nil {
			return notFound(err, "dispatch", d.ID)
		}

		if err := s.settle(ctx, q, now, row, DispatchFailed, FailureLost,
			&Result{Summary: summarySilentHandover}, nil, false); err != nil {
			return err
		}

		out.Lost = append(out.Lost, d.ID)

		after, err := q.GetTask(ctx, d.Task.ID)
		if err != nil {
			return notFound(err, "task", d.Task.ID)
		}

		// One that failed, at its second such ending or at the breaker, wakes its coordinator by itself.
		if TaskStatus(after.Status) == TaskReady {
			n := told.of(d)
			n.HandedOver = append(n.HandedOver, task)
			n.dispatchID = or(n.dispatchID, d.ID)
		}
	}

	for _, n := range told {
		if len(n.HandedOver) > 0 {
			n.Node, n.Since = node.Name, millis(node.LastSeenAt.Int64)
			out.Escalations = append(out.Escalations, Escalation{
				Kind: EscalationSilentHandover, DispatchID: n.dispatchID, Silence: &n.SilenceNotice,
			})
		}
	}

	return nil
}

// whyKept says why a Dispatch of a node silent past the limit does not end now, "" when it does.
func (s *Service) whyKept(ctx context.Context, q *store.Queries, p *placement, d store.UnsettledWorkRow,
) (string, error) {
	if d.Task.CancelRequestedAt.Valid {
		return stayCanceled, nil
	}

	if status := DispatchStatus(d.Status); status == DispatchStopping || status == DispatchStopUnknown {
		return stayStopping, nil
	}

	why, err := p.whyStays(ctx, q, d)
	if err != nil || why != "" {
		return why, err
	}

	if DispatchStatus(d.Status) != DispatchUnknown || !s.silent.releasable(d.ID, int(d.Epoch)) {
		return stayUnstated, nil
	}

	return "", nil
}

// SilenceNotice is what an escalation about silent nodes says: of a hand-over the node, since when it is silent, and
// the chat's Tasks that go on elsewhere and that wait; of a hold the silent nodes.
type SilenceNotice struct {
	Node       string
	Since      time.Time
	HandedOver []SilentTask
	Waiting    []SilentTask
	Nodes      []string
}

// SilentTask is a Task on a silent node, and why it stays there when it does.
type SilentTask struct {
	TaskID string `json:"task_id"`
	Why    string `json:"why,omitempty"`
}

func (n SilenceNotice) payload(p map[string]any) {
	if len(n.Nodes) > 0 {
		p["nodes"] = n.Nodes

		return
	}

	p["node"], p["silent_since"] = n.Node, n.Since.Format(time.RFC3339)
	p["handed_over"], p["waiting"] = n.HandedOver, nonNil(n.Waiting)
}

// chatNotice is a chat's notice, and the Dispatch whose Task its escalation is written on.
type chatNotice struct {
	SilenceNotice

	chat, dispatchID string
}

// chatNotices are one notice for each coordinator chat, in the order of the work, and one for the Runs without a chat.
type chatNotices []*chatNotice

func (c *chatNotices) of(d store.UnsettledWorkRow) *chatNotice {
	chat := d.Run.ChatID.String
	for _, n := range *c {
		if n.chat == chat {
			return n
		}
	}

	n := &chatNotice{chat: chat}
	*c = append(*c, n)

	return n
}

// tellHold writes the notice of a hold for each chat with work on the silent nodes. A hold that a restart of the
// control plane finds again was told already: since the second of its nodes fell silent.
func tellHold(ctx context.Context, q *store.Queries, holders []store.NodesWithWorkRow, out *Reaped) error {
	silent := make([]int64, 0, len(holders))
	names := make([]string, 0, len(holders))
	told := chatNotices{}
	tasks := map[string][]string{}

	for _, n := range holders {
		silent, names = append(silent, n.LastSeenAt.Int64), append(names, n.Name)

		work, err := q.UnsettledWork(ctx, store.UnsettledWorkParams{NodeID: n.ID, Statuses: activeDispatchStatuses()})
		if err != nil {
			return fmt.Errorf("listing the unsettled dispatches of node %s: %w", n.ID, err)
		}

		for _, d := range work {
			c := told.of(d)
			c.dispatchID = or(c.dispatchID, d.ID)
			tasks[c.chat] = append(tasks[c.chat], d.Task.ID)
		}
	}

	slices.Sort(silent)

	for _, c := range told {
		before := int64(0)

		for _, id := range tasks[c.chat] {
			n, err := q.CountTaskEscalationsSince(ctx, store.CountTaskEscalationsSinceParams{
				TaskID: nullString(id), Kind: string(EscalationSilentHold), Since: silent[SilentNodesHold-1],
			})
			if err != nil {
				return fmt.Errorf("reading the escalations of task %s: %w", id, err)
			}

			before += n
		}

		if before == 0 {
			c.Nodes = names
			out.Escalations = append(out.Escalations, Escalation{
				Kind: EscalationSilentHold, DispatchID: c.dispatchID, Silence: &c.SilenceNotice,
			})
		}
	}

	return nil
}

// unresolvable reports whether a Task's own model, profile or role routing is why resolve failed.
func unresolvable(err error) bool {
	return errors.Is(err, profilestore.ErrRoleEntry) || errors.Is(err, ErrInvalid) || errors.Is(err, ErrNotFound)
}
