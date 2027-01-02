package orchestration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// The scheduler (issue #19, PR 5): every ScheduleEvery, and whenever a commit
// signals, one pass goes through every ready Task and gives each a Dispatch
// when a node has room for its request (Orca coordinator.ts tick; Coder admits
// inside the acquisition transaction). Room is computed, the requests of a
// node's Dispatches against its allocatable (issue #731); the Bots share it.
// Each Bot has a guaranteed share, which orders who goes first as room frees,
// and may borrow any room that fits beyond it (Kueue's nominalQuota with no
// borrowingLimit, YARN's capacity under a maximum-capacity of 100 %). Nothing
// running is ever stopped to make room. A Task left ready is told why it waits
// (tasks.waiting_reason), as OpenMausBot's queued reason
// (server/host/queued-reason.ts).

// ServiceOption configures a Service.
type ServiceOption func(*Service)

// Scheduled is what one pass did.
type Scheduled struct {
	Created     []string
	Escalations []Escalation
}

// Schedule makes one pass in one transaction, with the VPA samples read ahead of it. When ReadDB shows no schedulable
// tasks, it returns without acquiring a BEGIN IMMEDIATE write transaction.
func (s *Service) Schedule(ctx context.Context) (Scheduled, error) {
	out := Scheduled{Created: []string{}, Escalations: []Escalation{}}

	at := s.clock.Now().UnixMilli()

	ready, err := s.read().ListSchedulableTasks(ctx, at)
	if err != nil {
		return Scheduled{}, fmt.Errorf("scheduling: listing ready tasks: %w", err)
	}

	if len(ready) == 0 {
		return out, nil
	}

	err = s.writeWithVPA(ctx, func(q *store.Queries, now int64, p *placement) error {
		ready, err := q.ListSchedulableTasks(ctx, now)
		if err != nil {
			return fmt.Errorf("listing ready tasks: %w", err)
		}

		// What a pass reads of each ready Task's Run and of the nodes it avoids is read once for all of them (issue
		// #1586): a pass writes neither a Run's repository and Connections nor a settled Dispatch.
		avoided, err := nodesToAvoid(ctx, q, now, ready)
		if err != nil {
			return err
		}

		ids := make([]string, len(ready))
		for i, row := range ready {
			ids[i] = row.TaskID
		}

		left, err := nodesHandedOverFrom(ctx, q, ids...)
		if err != nil {
			return err
		}

		queues, err := groupQueues(ctx, q, ready)
		if err != nil {
			return err
		}

		if p.told, err = readWaitBlocks(ctx, q); err != nil {
			return err
		}

		for g := nextQueue(queues, p.groups); g != nil; g = nextQueue(queues, p.groups) {
			task := g.tasks[0]
			g.tasks = g.tasks[1:]

			if err := s.scheduleTask(ctx, q, now, p, task.id, task.run, avoided[task.id], left[task.id],
				&out); err != nil {
				return err
			}
		}

		for _, e := range out.Escalations {
			if err := emitEscalation(ctx, q, now, e); err != nil {
				return err
			}
		}

		return nil
	})
	if err != nil {
		return Scheduled{}, fmt.Errorf("scheduling: %w", err)
	}

	return out, nil
}

// queue is one group's ready Tasks in a pass (issue #731): a Bot's, or ""
// the owner's Runs without a Bot, oldest Run first, then by position.
type queue struct {
	group     string
	guarantee int
	tasks     []queued
}

// queued is a ready Task and its Run, as the pass's list read them; a group's
// queue keeps the pass's order, oldest Run first.
type queued struct {
	id  string
	run store.Run
}

// groupQueues splits the ready Tasks, oldest Run first, into their groups' queues.
func groupQueues(ctx context.Context, q *store.Queries, ready []store.ListSchedulableTasksRow) ([]*queue, error) {
	var (
		out    []*queue
		byRun  = map[string]*queue{}
		byName = map[string]*queue{}
	)

	for _, row := range ready {
		g, ok := byRun[row.Run.ID]
		if !ok {
			group, guarantee, err := groupOfRun(ctx, q, row.Run)
			if err != nil {
				return nil, err
			}

			if g, ok = byName[group]; !ok {
				g = &queue{group: group, guarantee: guarantee}
				byName[group] = g
				out = append(out, g)
			}

			byRun[row.Run.ID] = g
		}

		g.tasks = append(g.tasks, queued{id: row.TaskID, run: row.Run})
	}

	return out, nil
}

// avoid is what a Task's recent Dispatches on a node say of it: the Task expired there (Nomad's rescheduling
// penalty), or its start failed there (issue #2261).
type avoid struct{ expired, startFailed bool }

// nodesToAvoid is, for each ready Task, the nodes it expired on or failed to start on within TaskExpiryPenaltyWindow.
func nodesToAvoid(ctx context.Context, q *store.Queries, now int64, ready []store.ListSchedulableTasksRow,
) (map[string]map[string]avoid, error) {
	out := make(map[string]map[string]avoid, len(ready))
	if len(ready) == 0 {
		return out, nil
	}

	ids := make([]string, len(ready))
	for i, row := range ready {
		ids[i] = row.TaskID
	}

	rows, err := q.NodesToAvoidForTasks(ctx, store.NodesToAvoidForTasksParams{
		TaskIds: ids, Since: now - TaskExpiryPenaltyWindow.Milliseconds(),
	})
	if err != nil {
		return nil, fmt.Errorf("reading the nodes the ready tasks avoid: %w", err)
	}

	for _, row := range rows {
		if out[row.TaskID] == nil {
			out[row.TaskID] = map[string]avoid{}
		}

		a := out[row.TaskID][row.NodeID]
		if row.StartFailed == 1 {
			a.startFailed = true
		} else {
			a.expired = true
		}
		out[row.TaskID][row.NodeID] = a
	}

	return out, nil
}

// nodesHandedOverFrom is, for each of the Tasks, the nodes its Dispatches were ended early on for their silence, until
// one of its Dispatches started on another node (issue #2929).
func nodesHandedOverFrom(ctx context.Context, q *store.Queries, taskIDs ...string,
) (map[string]map[string]bool, error) {
	out := map[string]map[string]bool{}
	if len(taskIDs) == 0 {
		return out, nil
	}

	rows, err := q.NodesHandedOverFrom(ctx, store.NodesHandedOverFromParams{
		HandedOver: summarySilentHandover, TaskIds: taskIDs,
	})
	if err != nil {
		return nil, fmt.Errorf("reading the nodes the tasks were handed over from: %w", err)
	}

	for _, row := range rows {
		if out[row.TaskID] == nil {
			out[row.TaskID] = map[string]bool{}
		}

		out[row.TaskID][row.NodeID] = true
	}

	return out, nil
}

// nextQueue is the group whose next Task is tried: of the groups with a Task
// not yet tried this pass, the one with the lowest used / guarantee, where
// used counts its unsettled Dispatches with those placed in this pass; equal
// ratios go to the group whose next Task's Run is older, then to the smaller
// group id. nil when every Task was tried. From YARN's
// PriorityUtilizationQueueOrderingPolicy, lowest used capacity relative to
// the guarantee first (PriorityUtilizationQueueOrderingPolicy.java:69-74),
// sorted again for each container (:251-259) and a queue with nothing pending
// skipped (AbstractLeafQueue.java:1199-1212); Kueue's classic order puts work
// under its nominal quota first, then FIFO (scheduler.go:1322-1345).
//
// A Task that fits nowhere does not hold the room: it waits, and the next
// Task, of its group or another, is tried, as Kueue's default BestEffortFIFO
// (clusterqueue_types.go:98-110; the owner's answer, 2026-11-17).
func nextQueue(queues []*queue, used map[string]int) *queue {
	var best *queue

	for _, g := range queues {
		if len(g.tasks) == 0 {
			continue
		}

		if best == nil || before(g, best, used) {
			best = g
		}
	}

	return best
}

// before reports whether group a goes before group b: its used / guarantee
// compared exactly, as fractions, then the older Run, then the smaller id.
func before(a, b *queue, used map[string]int) bool {
	if l, r := used[a.group]*b.guarantee, used[b.group]*a.guarantee; l != r {
		return l < r
	}

	// Two Tasks are never at one place in the pass's list, so the place cannot
	// say which Run is older: when the Runs were created can tie (PR #759).
	if a.tasks[0].run.CreatedAt != b.tasks[0].run.CreatedAt {
		return a.tasks[0].run.CreatedAt < b.tasks[0].run.CreatedAt
	}

	return a.group < b.group
}

// scheduleTask gives a ready Task a Dispatch, or records why it waits. run is
// the Task's Run, avoided the nodes it expired or failed to start on lately and left the ones it was handed over from,
// as the pass read them.
func (s *Service) scheduleTask(ctx context.Context, q *store.Queries, now int64, p *placement, taskID string,
	run store.Run, avoided map[string]avoid, left map[string]bool, out *Scheduled,
) error {
	task, err := q.GetTask(ctx, taskID)
	if err != nil {
		return notFound(err, "task", taskID)
	}

	r, err := resolve(ctx, q, task)
	if err != nil {
		// A Task whose own model or profile cannot be resolved (a model named without its provider, issue #1002, or
		// one no provider offers now) waits with the reason, and the owner is told; the other Tasks of the pass go
		// on, as a role entry that is unavailable does.
		if unresolvable(err) {
			if err := p.told.note(ctx, q, now, task, run, err.Error()); err != nil {
				return err
			}
			return s.wait(ctx, q, now, task, err.Error(), out)
		}
		return err
	}

	host := hostOf(run, task)
	host.left = left
	r = p.sized(r, host)

	if len(r.chain) > 0 && !strictRuntime(task) {
		entry := r.chain[r.chainIndex]
		logins, err := refusedLoginsOfTask(ctx, q, task)
		if err != nil {
			return err
		}
		if p.loginStillRefused(r, logins[entry]) {
			r.loginRefused, r.handoffFrom, r.handoffReason = true, entryName(entry), ChainHandoffNeedsAuth
		}
	}

	held, stale, heldUsageLimit, err := heldByRateLimit(ctx, q, p, task, r)
	if err != nil {
		return err
	}

	// A Task held on a later entry of its chain goes back to an earlier one that is free again (issue #1424). tried
	// is why each other entry of the chain could not run, as placement found it, for the waiting reason.
	var spec *DispatchSpec
	var tried []string
	if r.chainIndex > 0 && (held || p.roleCoolingUntil(r) != 0) {
		var back resolved
		spec, back, err = placeEarlierEntry(ctx, q, p, task, r, host, avoided, &tried)
		if err != nil {
			return err
		}
		if spec != nil {
			r = back
		}
	}
	earlier := len(tried) // the lines of the entries before its own, which go before its own line
	// Held on its entry, it goes down the chain as it is now when that has an entry for it its chain did not have
	// when the wait was set (issue #1446).
	if spec == nil && held && !stale {
		var down resolved
		spec, down, _, err = placeRoleBackup(ctx, q, p, task, r, host, avoided, "", &tried)
		if err != nil {
			return err
		}
		if spec == nil {
			// Its not_before holds it; why it waits on its entry was said when it was set, and stays the first line.
			// When unset (or downgrading out of usage_limit), follow the holding Dispatch's own account and cooldown
			// length rather than the runtime group (issue #2027). The other lines are made again each pass.
			if err := p.noteBlocked(ctx, q, now, task, run, r, "", tried); err != nil {
				return err
			}
			first, _, _ := strings.Cut(task.WaitingReason.String, "\n")
			heldReason := ReasonAccountsCooling
			if heldUsageLimit {
				heldReason = ReasonUsageLimit
			}
			if first == "" || (first == ReasonUsageLimit && !heldUsageLimit) {
				first = heldReason
			}
			cause, err := p.causeOfWait(ctx, q, task, r)
			if err != nil {
				return err
			}
			lines := append(cause, p.withOwnLine(task, r, true, first, tried, earlier)...)
			shown, err := chainWait(ctx, q, task, first, lines)
			if err != nil || (!task.WaitingReason.Valid && shown == first && first != ReasonUsageLimit) {
				return err
			}
			return recordTaskWait(ctx, q, task, shown)
		}
		r = down
	}

	if spec == nil {
		var reason string
		// When the current entry exhausted its rate_limited retries (issue
		// #1827), advance down the chain before retrying it again, unless a new
		// account for its runtime was freed since (#1424) or a non-gateway
		// entry still has an untried free account (#2866).
		exhausted := r.rateLimitExhausted &&
			!(r.gateway && p.freedSince(r, r.gatewayObserved)) &&
			!(!r.gateway && p.hasUntriedFreeAccount(r.runtime, r.model, r.rateLimitTriedAccounts))
		// An entry whose Dispatch ended worker_error lately is skipped by the Tasks of its role and kind (issue #1997).
		exhausted = exhausted || p.failedEntryUntil(r) != 0 || r.loginRefused
		triedBackup := false
		if exhausted && len(r.chain) > 0 {
			triedBackup = true
			var why string
			spec, r, why, err = placeRoleBackup(ctx, q, p, task, r, host, avoided, "", &tried)
			if err != nil {
				return err
			}
			if r.loginRefused {
				reason = why // it is not placed on its own entry, so this is why it waits
			}
		}

		if spec == nil {
			// An entry whose Dispatch failed lately is not placed again by a Task no backup took: it waits there, as it
			// does for a cooling account (issue #1997).
			if !r.loginRefused && (strictRuntime(task) || p.failedEntryUntil(r) == 0) {
				spec, reason, err = placeTask(ctx, q, p, task, &r, host.asking(r), avoided)
				if err != nil {
					return err
				}
			}
			// Its entry's accounts only run as many other workers as they may (issue #2067): it says so, and goes down
			// its chain once it has waited EntryFullWait (placeRoleBackup), whether or not its hosts are full or low
			// on memory too (issue #2074): the entry has no room before a host does. A Task resuming a session bound to
			// its own account waits on that account instead (issue #2092). Other waits that do not end by themselves
			// are left as they were.
			bound, onLimit := false, false
			if spec == nil && !r.gateway && p.full(r.runtime, r.model) {
				bound, err = taskBoundToAccount(ctx, q, p, task, r)
				if err != nil {
					return err
				}
				// An account resting on usage_limit shows its reason but does not hold its Task on a full entry
				// (issue #2859).
				onLimit = bound && taskOnUsageLimit(ctx, q, p, task, r.model)
			}
			// A Task waiting for the node it names says so, however busy its accounts are (issue #2297).
			full := spec == nil && !r.gateway && !bound && p.full(r.runtime, r.model) &&
				!strings.HasPrefix(reason, ReasonNamedNodeOffline) &&
				(resolvesByItself(reason) || reason == ReasonNodesLowMemory)

			// A Task that waits only for a limit to reset goes down its chain: its role's, or its profile's fallbacks
			// (issue #1336).
			triedChain := !triedBackup && spec == nil && len(r.chain) > 0 &&
				(reason == "" || reason == ReasonNoAccount || full || onLimit)
			if triedChain {
				before := reason
				spec, r, reason, err = placeRoleBackup(ctx, q, p, task, r, host, avoided, reason, &tried)
				if err != nil {
					return err
				}
				// A backup that cannot run does not turn a usage_limit wait on its own account into an
				// unplaceable one (issue #2859).
				if spec == nil && onLimit && !full {
					reason = before
				}
			}

			if spec == nil {
				cooling := p.gatewayCoolingUntil(r) != 0 && !r.loginRefused
				blockedBy := reason
				switch {
				case r.loginRefused:
					blockedBy = ReasonLoginRequired
				case cooling || full:
					blockedBy = ""
				}
				if err := p.noteBlocked(ctx, q, now, task, run, r, blockedBy, tried); err != nil {
					return err
				}
				if full {
					// Its own entry frees when one of its workers ends, whatever its chain found.
					reason = p.fullReason(r)
				}
				shown := or(reason, taskCoolingWaitReason(ctx, q, p, task, r))
				if full {
					reason = ""
				}
				if cooling {
					shown = ReasonAccountsCooling
					if wait := p.gatewayCooling[[2]string{r.gatewayRoute, r.model}]; wait.until > now {
						shown = gatewayCoolingReason(r.model, wait.until)
					}
				}
				if r.loginRefused {
					shown = ReasonLoginRequired
					tried = append(tried, entryName(r.chain[r.chainIndex])+loginSkipped)
				}
				var cause []string
				if cooling || shown == ReasonAccountsCooling || shown == ReasonUsageLimit ||
					shown == ReasonLoginRequired || shown == ReasonNoAccount {
					if cause, err = p.causeOfWait(ctx, q, task, r); err != nil {
						return err
					}
				}
				if triedChain || triedBackup || len(tried) > 0 || len(cause) > 0 {
					lines := append(cause, p.withOwnLine(task, r, held && !stale, shown, tried, earlier)...)
					if shown, err = chainWait(ctx, q, task, shown, lines); err != nil {
						return err
					}
				}
				if cooling {
					return recordTaskWait(ctx, q, task, shown)
				}
				return s.waitShowing(ctx, q, now, task, reason, shown, out)
			}
		}
	}

	if held {
		if err := q.SetTaskNotBefore(ctx, store.SetTaskNotBeforeParams{Now: now, ID: task.ID}); err != nil {
			return fmt.Errorf("ending the wait of task %s: %w", task.ID, err)
		}
		task.NotBefore = sql.NullInt64{}
	}

	told := int64(1)

	if r.fallbackFor != "" {
		told, err = q.CountFallbacksOfRun(ctx, store.CountFallbacksOfRunParams{
			RunID: task.RunID, FallbackFor: nullString(r.fallbackFor),
			FallbackUntil: sql.NullInt64{Int64: r.fallbackUntil, Valid: true},
		})
		if err != nil {
			return fmt.Errorf("reading the fallbacks of run %s: %w", task.RunID, err)
		}
	}

	id := s.newID("dsp")
	if err := s.createDispatch(ctx, q, now, id, task, run, host, *spec, p, r); err != nil {
		return err
	}

	if err := p.told.note(ctx, q, now, task, run, ""); err != nil {
		return err
	}

	out.Created = append(out.Created, id)
	if r.gateway {
		p.unanswered[r.model] = now
	}

	if told == 0 {
		fallback := r.profile
		if len(r.chain) > 0 {
			fallback = r.model
		}
		out.Escalations = append(out.Escalations, Escalation{
			Kind: EscalationFallback, DispatchID: id, Profile: r.fallbackFor, Fallback: fallback,
			Until: r.fallbackUntil,
		})
	}

	return nil
}

// runBot is the Bot that created a Run: its id, "" for a Run no Bot created
// (the owner's), and the Bot when it is still there. A Run a coordinator
// created in a chat without its Bot recorded is that chat's Bot's.
func runBot(ctx context.Context, q *store.Queries, run store.Run) (string, Bot, bool, error) {
	id := run.BotID.String

	if !run.BotID.Valid && run.ChatID.Valid && run.CoordinatorTokenID.Valid {
		chat, err := q.GetChat(ctx, run.ChatID.String)
		if err != nil {
			return "", Bot{}, false, notFound(err, "chat", run.ChatID.String)
		}

		id = chat.BotID
	}

	if id == "" {
		return "", Bot{}, false, nil
	}

	bot, found, err := botIfAny(ctx, q, id)

	return id, bot, found, err
}

// runGroup is the group a Run's Dispatches count in (issue #660), its Bot's
// id or "" for the owner's Runs without a Bot, and the group's guarantee
// (issue #731): the Bot's own, else BotGuaranteeDefault.
// CountActiveDispatchesPerBot groups the same way.
func runGroup(ctx context.Context, q *store.Queries, runID string) (string, int, error) {
	run, err := q.GetRun(ctx, runID)
	if err != nil {
		return "", 0, notFound(err, "run", runID)
	}

	return groupOfRun(ctx, q, run)
}

// groupOfRun is runGroup of a Run already read.
func groupOfRun(ctx context.Context, q *store.Queries, run store.Run) (string, int, error) {
	id, bot, found, err := runBot(ctx, q, run)
	if err != nil {
		return "", 0, err
	}

	if !found {
		return id, BotGuaranteeDefault, nil
	}

	return id, bot.Guarantee(), nil
}

// placeHandoff is where a backup takes over a Conversation's work: on its
// node, where the worktree is, in that worktree. No reference has more than
// one machine; Orca and t3code keep the working directory when a session
// moves to another agent, and here that directory is on one node (inferred).
// A node made named-only since takes no new Conversation of a Task that does
// not name it (issue #2297), so the backup starts as new work does instead.
func placeHandoff(p *placement, task store.Task, conv store.Conversation, b resolved, host where,
	avoided map[string]avoid,
) (*DispatchSpec, string) {
	if p.gatewayCoolingUntil(b) != 0 || p.asksAlone(b) {
		return nil, ""
	}
	if n, ok := p.nodes[conv.NodeID]; ok && !n.chooses(host) {
		return placeNew(p, task, b, host, avoided)
	}
	if p.checkNodeFit(conv.NodeID, b.runtime, p.onNode(conv.NodeID, host)) != nil {
		return nil, p.namedDown(host)
	}

	account := profilestore.GatewayAccountRef
	if !b.gateway {
		account, _ = p.pickAccountForModel(b.runtime, b.model, b.rateLimitTriedAccounts)
	}

	if account == "" || (b.gateway && !p.gatewayHasAccount(b.accounts)) {
		return nil, ""
	}
	if p.lowDisk(conv.NodeID) {
		return nil, ReasonNodesLowDisk
	}

	return &DispatchSpec{NodeID: conv.NodeID, Worktree: conv.Worktree, Runtime: b.runtime, AccountRef: account}, ""
}

// mayHandOff reports whether a Task whose worker met a limit under way may
// be taken over by a backup of its profile:
//
//   - it does not name only its runtime, and its profile lists backups;
//   - its chain has an entry after its own, or, with back, any other entry: one that rests is skipped when it is
//     placed, and one that recovered may take the Task again (issue #2749). A Task on the last entry is held on its
//     rest by its not_before (back false: the settle of a rate limit); the scheduler's pass looks back up the chain;
//   - no request to a service was approved for it: what its worker did
//     outside the worktree cannot be seen there, and could be done twice
//     (OpenClaw, replay-state.ts: a tool with side effects makes a run unsafe
//     to replay; omp, turn-recovery.ts). A write the owner's policy allows
//     without asking leaves no record with the Task and is not seen.
//
// A Task that waits on a question or a gate is not ready, so the scheduler
// never asks about it (OpenMausBot sends nothing again while a question waits).
func mayHandOff(ctx context.Context, q *store.Queries, task store.Task, back bool) (bool, error) {
	if strictRuntime(task) {
		return false, nil
	}
	last, err := q.LastDispatchOfTask(ctx, task.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if last.RoleChain != "" {
		// The entries after its own in the chain as it is now, its own found by what it is, or the whole chain when
		// the routing has it no more (issue #1446; omp, findRetryFallbackCandidates).
		stored, err := dispatchRoleChain(last)
		if err != nil {
			return false, err
		}
		version, err := q.GetProfileVersion(ctx, last.ProfileVersionID.String)
		if err != nil {
			return false, notFound(err, "profile version", last.ProfileVersionID.String)
		}
		current, _, err := currentChain(ctx, q, task, version)
		switch {
		case errors.Is(err, ErrInvalid) || errors.Is(err, ErrNotFound) || errors.Is(err, profilestore.ErrRoleEntry):
			return false, nil
		case err != nil:
			return false, err
		}
		if len(current) < 2 || (!back && entryIndex(current, stored[last.ChainEntry.Int64-1])+1 >= len(current)) {
			return false, nil
		}
		return handoffWithoutApprovedWrites(ctx, q, task.ID)
	}

	// A Dispatch that ran down no chain has no later entry to hand off to (issue #1336).
	return false, nil
}

func handoffWithoutApprovedWrites(ctx context.Context, q *store.Queries, taskID string) (bool, error) {
	wrote, err := q.CountApprovedOfTask(ctx, nullString(taskID))
	if err != nil {
		return false, fmt.Errorf("reading the approvals of task %s: %w", taskID, err)
	}

	return wrote == 0, nil
}

// placeTask chooses where a ready Task runs. It returns no spec when the Task
// must wait, with the reason to escalate if the wait lasts ("" for one that
// resolves by itself, such as a cooling account).
func placeTask(ctx context.Context, q *store.Queries, p *placement, task store.Task, r *resolved, host where,
	avoided map[string]avoid,
) (*DispatchSpec, string, error) {
	if p.gatewayCoolingUntil(*r) != 0 || p.asksAlone(*r) {
		return nil, "", nil
	}

	conv, open, err := openConversation(ctx, q, task.ID)
	if err != nil {
		return nil, "", err
	}

	// A Task the routing moved to another entry leaves its Conversation, which no model answered, for a new one in
	// its worktree, as going back up its chain does (issue #1446).
	if open && r.moved {
		spec, reason := placeHandoff(p, task, conv, *r, host, avoided)
		return spec, reason, nil
	}

	if open {
		// A Conversation begun under a node's Claude account before issue #381 does not go on.
		if profilestore.GatewayOnly(conv.Runtime) && conv.AccountRef != profilestore.GatewayAccountRef {
			return nil, ReasonNeedsGateway, nil
		}

		// It runs on its own node, where its worktree is, and its request must fit there (issue #731), capped to what
		// that node can give (issue #2714).
		bound := p.onNode(conv.NodeID, host)
		if p.atLimit(conv.NodeID, conv.Runtime, bound) {
			return nil, ReasonNodesFull, nil
		}

		if p.tooSmall(conv.NodeID, conv.Runtime, bound) {
			return nil, ReasonNoNodeFits, nil
		}

		fits := p.checkNodeFit(conv.NodeID, conv.Runtime, bound) == nil
		if !fits {
			return nil, or(p.namedDown(host), ReasonNoNode), nil
		}
		if len(r.chain) > 0 && r.gateway {
			if !p.gatewayHasAccount(r.accounts) {
				return nil, ReasonNoAccount, nil
			}
		}

		switch usable, cooling := p.accountUsableForModel(conv.Runtime, conv.AccountRef, r.model); {
		case !usable && p.accountGoneForGood(conv.Runtime, conv.AccountRef):
			// Its account will not serve again by itself: the Task goes on under another account of its entry, in its
			// worktree, as a session leaves its home account while that one rests (subscription.Token; issue #2401).
			// With no other account free, it waits as a Task bound to no account does: for a busy or cooling one, or
			// for none at all (placeNew).
			spec, reason := placeHandoff(p, task, conv, *r, host, avoided)
			if spec != nil {
				r.handoff = spec.NodeID == conv.NodeID
			}
			if spec == nil && reason == "" && p.noAccountFor(*r) {
				reason = ReasonNoAccount
			}
			return spec, reason, nil
		case !usable && p.accountOnUsageLimit(conv.Runtime, conv.AccountRef, r.model):
			// An account resting on usage_limit hands off in its worktree with handoffSpec to another free account of
			// the same entry, rather than waiting hours or days for its reset (issue #2859). When no other account of
			// the entry is free, placement falls through to placeRoleBackup or keeps #2092's usage_limit wait.
			may, err := handoffWithoutApprovedWrites(ctx, q, task.ID)
			if err != nil {
				return nil, "", err
			}
			if !may {
				return nil, "", nil
			}
			spec, reason := placeHandoff(p, task, conv, *r, host, avoided)
			if spec != nil {
				r.handoff = spec.NodeID == conv.NodeID
			}
			return spec, reason, nil
		case cooling:
			// A follow-up turn whose startup was refused for the model/provider on this account hands off in the
			// same worktree to another free account of the same entry instead of waiting for the cooling account
			// (issue #2866).
			if last, err := q.LastDispatchOfTask(ctx, task.ID); err == nil &&
				last.ConversationID == conv.ID && startupRateLimited(last) {
				spec, reason := placeHandoff(p, task, conv, *r, host, avoided)
				if spec != nil || reason != "" {
					return spec, reason, nil
				}
			}
			return nil, "", nil
		case !usable:
			return nil, ReasonNoAccount, nil
		}
		if p.lowDisk(conv.NodeID) {
			return nil, ReasonNodesLowDisk, nil
		}

		return &DispatchSpec{Continue: true}, "", nil
	}

	// If the previous Dispatch failed while resuming its CLI session (e.g. codex exec resume), hand off in the same
	// worktree on the same node with a fresh Conversation so edited files are preserved (issue #688).
	if last, err := q.LastDispatchOfTask(ctx, task.ID); err == nil && last.ResumeFailed == 1 {
		if prevConv, err := q.GetConversation(ctx, last.ConversationID); err == nil {
			spec, reason := placeHandoff(p, task, prevConv, *r, host, avoided)
			if spec != nil || reason != "" {
				return spec, reason, nil
			}
		}
	}

	spec, reason := placeNew(p, task, *r, host, avoided)

	return spec, reason, nil
}

// placeNew chooses the node and the account of a Task's new Conversation.
func placeNew(p *placement, task store.Task, r resolved, host where, avoided map[string]avoid,
) (*DispatchSpec, string) {
	if p.gatewayCoolingUntil(r) != 0 || p.asksAlone(r) {
		return nil, ""
	}
	runtime := r.runtime

	if !r.gateway && profilestore.GatewayOnly(runtime) {
		return nil, ReasonNeedsGateway
	}

	n := p.pickNode(runtime, host, avoided)
	if runtime == "" || n == nil {
		if down := p.namedDown(host); down != "" {
			return nil, down
		}

		// Only nodes it was handed over from are left: it has no node, whatever those reach (issue #2929).
		if len(host.left) > 0 && !p.anyTakes(host) {
			return nil, ReasonNoNode
		}

		// A Run without a repository has no host to reach: with no node connected, it has no node.
		if host.host != "" && !p.anyReaches(host) {
			return nil, ReasonNoNodeReaches + host.host
		}

		if missing := p.anyHas(host); missing != "" {
			return nil, ReasonNoNodeHasTool + missing
		}

		lowDisk := func() (*DispatchSpec, string) {
			availability := p.availabilityForModel(runtime, r.gateway, r.accounts, r.model, host)
			if availability.Reason == ReasonAccountsCooling {
				return nil, ""
			}
			if !availability.Available {
				return nil, availability.Reason
			}
			return nil, ReasonNodesLowDisk
		}

		if runtime != "" && p.diskPreventsPlacement(runtime, host, true) {
			return lowDisk()
		}

		if runtime != "" && p.anyAtLimit(runtime, host) {
			if p.onlySliceKeepsOut(runtime, host, avoided) {
				return nil, ReasonLargeNodesFull
			}

			return nil, ReasonNodesFull
		}

		if runtime != "" && p.anyBusy(runtime, host) {
			return nil, ReasonNodesBusy
		}

		if runtime != "" && p.anyLowMemory(runtime, host) {
			return nil, ReasonNodesLowMemory
		}

		if runtime != "" && p.diskPreventsPlacement(runtime, host, false) {
			return lowDisk()
		}

		if runtime != "" && p.anyTooSmall(runtime, host) {
			return nil, ReasonNoNodeFits
		}

		return nil, ReasonNoNode
	}

	// A model the gateway serves needs no account on a node (issue #107).
	account, cooling := profilestore.GatewayAccountRef, false
	if !r.gateway {
		account, cooling = p.pickAccountForModel(runtime, r.model, r.rateLimitTriedAccounts)
	}
	switch {
	case cooling && account == "":
		return nil, ""
	case account == "", r.gateway && !p.gatewayHasAccount(r.accounts):
		return nil, ReasonNoAccount
	}

	return &DispatchSpec{
		NodeID: n.row.ID, Worktree: path.Join(n.row.WorktreeRoot.String, task.RunID, task.ID),
		Runtime: runtime, AccountRef: account,
	}, ""
}

// hostOf is what a Task's work needs of a node: the git host of its Run's
// repository, "" for a Run without one, and the tools its Connections are
// called with.
func hostOf(run store.Run, task store.Task) where {
	return where{
		host: run.RepoHost.String, repo: or(task.PushRepo.String, run.Repo.String),
		tools:        toolsOf(splitUses(run.Uses)),
		taskBranches: task.PushBranch.Valid || task.StartFrom.Valid || task.PrBase.Valid || task.PushRepo.Valid,
		node:         task.NodeID.String,
	}
}

// wait leaves a ready Task without a Dispatch this pass: it records why
// (issue #660), only when that changed and without touching the Task's
// updated_at, and escalates a wait that does not resolve by itself. reason
// is "" for a Task that waits for a cooling account.
func (s *Service) wait(ctx context.Context, q *store.Queries, now int64, task store.Task, reason string,
	out *Scheduled,
) error {
	return s.waitShowing(ctx, q, now, task, reason, or(reason, ReasonAccountsCooling), out)
}

// waitShowing is wait with the text the Task shows: the reason, with a line for each other entry of its chain when it
// was tried (chainWait).
func (s *Service) waitShowing(ctx context.Context, q *store.Queries, now int64, task store.Task, reason, shown string,
	out *Scheduled,
) error {
	if err := recordTaskWait(ctx, q, task, shown); err != nil {
		return err
	}

	if resolvesByItself(reason) {
		return nil
	}

	if err := reviewWaits(ctx, q, now, task, shown); err != nil {
		return err
	}

	return s.unplaceable(ctx, q, now, task, reason, out)
}

func recordTaskWait(ctx context.Context, q *store.Queries, task store.Task, shown string) error {
	if !task.WaitingReason.Valid || task.WaitingReason.String != shown {
		if err := q.SetTaskWaitingReason(ctx, store.SetTaskWaitingReasonParams{
			WaitingReason: nullString(shown), ID: task.ID,
		}); err != nil {
			return fmt.Errorf("recording why task %s waits: %w", task.ID, err)
		}
	}

	return nil
}

// resolvesByItself reports whether a wait ends without anyone acting: a
// cooling account, every node that could run it full or busy now, or the node it
// names offline. Such a wait is not escalated.
func resolvesByItself(reason string) bool {
	return reason == "" || reason == ReasonAccountsCooling || reason == ReasonUsageLimit ||
		reason == ReasonNodesFull || reason == ReasonLargeNodesFull || reason == ReasonNodesLowDisk ||
		reason == ReasonNodesBusy || strings.HasPrefix(reason, ReasonNamedNodeOffline)
}

// waitingSince is when a ready Task began to wait, from what the store keeps, so that a restart of the control plane
// does not start it again: when it became ready (tasks.updated_at, which neither a pass nor recording why it waits
// rewrites), or when its not_before ended, if later.
func waitingSince(task store.Task) int64 {
	since := task.UpdatedAt
	if task.NotBefore.Valid {
		since = max(since, task.NotBefore.Int64)
	}

	return since
}

// unplaceable escalates a Task that has waited UnplaceableAfter for a node or
// an account, once each time it becomes ready.
func (s *Service) unplaceable(ctx context.Context, q *store.Queries, now int64, task store.Task, reason string,
	out *Scheduled,
) error {
	since := waitingSince(task)

	if now-since < UnplaceableAfter.Milliseconds() {
		return nil
	}

	n, err := q.CountTaskEscalationsSince(ctx, store.CountTaskEscalationsSinceParams{
		TaskID: nullString(task.ID), Kind: string(EscalationUnplaceable), Since: since,
	})
	if err != nil {
		return fmt.Errorf("reading the escalations of task %s: %w", task.ID, err)
	}

	if n == 0 {
		out.Escalations = append(out.Escalations, Escalation{
			Kind: EscalationUnplaceable, TaskID: task.ID, Reason: reason,
		})
	}

	return nil
}

// Loop runs Reap and then Schedule every ScheduleEvery and whenever a
// scheduler-relevant commit signals, until ctx ends. A signal from its own
// pass is dropped; the next tick covers any commit that came during the pass.
func (s *Service) Loop(ctx context.Context) error {
	wake := s.SubscribeTopics(ctx, TopicOrchestration, TopicProfiles)
	tick := time.NewTicker(ScheduleEvery)

	defer tick.Stop()

	for {
		if _, err := s.Reap(ctx); err != nil {
			return loopErr(ctx, err)
		}

		if _, err := s.Schedule(ctx); err != nil {
			return loopErr(ctx, err)
		}

		select {
		case <-wake:
		default:
		}

		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		case <-wake:
		}
	}
}

// loopErr drops the error of a pass cut short because ctx ended.
func loopErr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return nil //nolint:nilerr // ending with ctx is how the loop stops, not a failure
	}

	return err
}

func or(a, b string) string {
	if a != "" {
		return a
	}

	return b
}

// heldByRateLimit reports whether a Task's not_before, set when its last Dispatch was rate limited, still holds it,
// and whether that wait is stale: the gateway serves its model, and an account of the model's runtime became able to
// serve since (placement.freedSince), with no Dispatch of the model asking yet (issue #1424). A back-off after another
// failure is not one: the Task is not listed while it waits (ListSchedulableTasks).
func heldByRateLimit(ctx context.Context, q *store.Queries, p *placement, task store.Task, r resolved,
) (held, stale, usageLimit bool, err error) {
	if !task.NotBefore.Valid || task.NotBefore.Int64 <= p.now {
		return false, false, false, nil
	}
	last, err := q.LastDispatchOfTask(ctx, task.ID)
	if err != nil {
		return false, false, false, fmt.Errorf("reading the last dispatch of task %s: %w", task.ID, err)
	}
	if FailureClass(last.FailureClass.String) != FailureRateLimited {
		return true, false, false, nil
	}
	if r.moved {
		return true, true, false, nil // the wait was for the entry the routing moved it from (issue #1446)
	}
	since := last.SettledAt.Int64
	stale = r.gateway && p.freedSince(r, since) && p.mayAsk(r.model, since)
	if !stale && !r.gateway {
		usageLimit = heldOnUsageLimit(ctx, q, p, last)
	}
	return true, stale, usageLimit, nil
}

// heldOnUsageLimit reports whether the rate-limited Dispatch holding a Task via not_before hit a usage limit on its
// own account and that account still rests on CoolingUsageLimit (issue #2027, #2040).
func heldOnUsageLimit(ctx context.Context, q *store.Queries, p *placement, last store.Dispatch) bool {
	res, ok := dispatchResult(last)
	if !ok || res.CoolingCode != CoolingUsageLimit {
		return false
	}
	conv, err := q.GetConversation(ctx, last.ConversationID)
	if err != nil {
		return false
	}
	return p.accountOnUsageLimit(conv.Runtime, conv.AccountRef, last.Model.String)
}

// boundToOwnAccount reports whether a Task resumes an open Conversation bound to its own worker account (not a gateway
// model and not moved by routing to another entry; issue #2092). An account out of use for good binds it no more
// (accountGoneForGood, issue #2401).
func (p *placement) boundToOwnAccount(conv store.Conversation, open bool, r resolved) bool {
	return !r.gateway && !r.moved && open && conv.AccountRef != "" && conv.AccountRef != profilestore.GatewayAccountRef &&
		!p.accountGoneForGood(conv.Runtime, conv.AccountRef)
}

func taskBoundToAccount(ctx context.Context, q *store.Queries, p *placement, task store.Task, r resolved,
) (bool, error) {
	if r.gateway || r.moved {
		return false, nil
	}
	conv, open, err := openConversation(ctx, q, task.ID)
	if err != nil {
		return false, err
	}
	return p.boundToOwnAccount(conv, open, r), nil
}

func taskOnUsageLimit(ctx context.Context, q *store.Queries, p *placement, task store.Task, model string) bool {
	conv, _, err := openConversation(ctx, q, task.ID)
	return err == nil && p.accountOnUsageLimit(conv.Runtime, conv.AccountRef, model)
}

// taskCoolingWaitReason follows a Task's own account when it continues an open Conversation, and the runtime's
// worker accounts otherwise (issue #2027).
func taskCoolingWaitReason(ctx context.Context, q *store.Queries, p *placement, task store.Task, r resolved) string {
	if !r.gateway && !r.moved {
		if conv, open, err := openConversation(ctx, q, task.ID); err == nil && p.boundToOwnAccount(conv, open, r) {
			if p.accountOnUsageLimit(conv.Runtime, conv.AccountRef, r.model) {
				return ReasonUsageLimit
			}
			return ReasonAccountsCooling
		}
	}
	return p.coolingWaitReason(r)
}

// placeEarlierEntry places a Task that waits on an entry of its chain past the first on the first earlier entry that
// is free now (issue #1424). The rules of going down the chain hold going back up: a Task that names only its
// runtime stays on it, the chain was made without its author's vendor (chosenRoleChain), and a
// Conversation a model answered in stays on its model, the Task's work there in its CLI's session, so only one whose
// requests the gateway refused itself before any model answered (outcome no_account) is left, as a Conversation whose
// worker never began is closed (CloseNeverStarted). Its worktree is kept, as a handoff keeps it, and a request to a
// service approved for the Task keeps it where it is (mayHandOff). That a Task goes back up its chain is inference: no
// reference has a chain held across attempts.
func placeEarlierEntry(ctx context.Context, q *store.Queries, p *placement, task store.Task, r resolved, host where,
	avoided map[string]avoid, tried *[]string,
) (*DispatchSpec, resolved, error) {
	if r.chainIndex == 0 || strictRuntime(task) {
		return nil, r, nil
	}
	conv, open, err := openConversation(ctx, q, task.ID)
	if err != nil {
		return nil, r, err
	}
	if open {
		if conv.AccountRef != profilestore.GatewayAccountRef {
			return nil, r, nil
		}
		answered, err := q.ConversationAnswered(ctx, conv.ID)
		if err != nil {
			return nil, r, fmt.Errorf("reading whether conversation %s was answered: %w", conv.ID, err)
		}
		if answered {
			return nil, r, nil
		}
	}
	if conv.ID != "" {
		may, err := handoffWithoutApprovedWrites(ctx, q, task.ID)
		if err != nil || !may {
			return nil, r, err
		}
	}
	last, err := q.LastDispatchOfTask(ctx, task.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, r, nil
	}
	if err != nil {
		return nil, r, fmt.Errorf("reading the last dispatch of task %s: %w", task.ID, err)
	}
	version, err := q.GetProfileVersion(ctx, r.versionID)
	if err != nil {
		return nil, r, notFound(err, "profile version", r.versionID)
	}
	refused, err := refusedVendors(ctx, q, last)
	if err != nil {
		return nil, r, err
	}
	logins, err := refusedLogins(ctx, q, task, last)
	if err != nil {
		return nil, r, err
	}
	exhausted, err := exhaustedRateLimitEntries(ctx, q, last, len(r.chain))
	if err != nil {
		return nil, r, err
	}
	for index := range r.chainIndex {
		name := entryName(r.chain[index])
		vendor, err := profilestore.EntryVendorTx(ctx, q, r.chain[index])
		if err != nil {
			return nil, r, err
		}
		if vendor != "" && refused[vendor] {
			*tried = append(*tried, name+": skipped, its vendor refused this Task")
			continue
		}
		earlier, err := resolveRoleEntry(ctx, q, version, task, r.chain, index)
		if errors.Is(err, profilestore.ErrRoleEntry) {
			*tried = append(*tried, err.Error())
			continue
		}
		if err != nil {
			return nil, r, err
		}
		if p.loginStillRefused(earlier, logins[r.chain[index]]) {
			*tried = append(*tried, name+loginSkipped)
			continue
		}
		earlier = p.sized(earlier, host)
		// The Task's last rate limit came after the entry's: a rest of the entry that ended since is news to it, as an
		// account freed since is (#2666). One that ended before the Task moved on is not.
		if e, ok := exhausted[r.chain[index]]; ok && !(earlier.gateway && p.freedSince(earlier, e.settledAt)) &&
			!e.restEndedSince(last.SettledAt.Int64, p.now) {
			*tried = append(*tried, name+": skipped, rate limit kept moving")
			continue
		}
		earlier.stored, earlier.fresh = r.stored, len(r.stored) > 0 && entryIndex(r.stored, r.chain[index]) < 0
		if rests := p.roleCoolingUntil(earlier); rests != 0 {
			*tried = append(*tried, restingLine(name, rests))
			continue
		}
		var spec *DispatchSpec
		var wait string
		if open {
			spec, wait = placeHandoff(p, task, conv, earlier, host.asking(earlier), avoided)
		} else {
			spec, wait = placeNew(p, task, earlier, host.asking(earlier), avoided)
		}
		if spec == nil {
			*tried = append(*tried, p.unplacedLine(name, earlier, wait))
			continue
		}
		earlier.handoff = open && last.Handoff == 1 && spec.NodeID == conv.NodeID
		if index > 0 {
			earlier.fallbackFor, earlier.fallbackUntil = r.fallbackFor, r.fallbackUntil
		}
		return spec, earlier, nil
	}
	return nil, r, nil
}
