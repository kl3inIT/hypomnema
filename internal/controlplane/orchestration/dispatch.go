package orchestration

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agyquota"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// The Dispatch lifecycle (issue #19, PR 2): the coordinator creates a
// Dispatch for a ready Task, a node accepts it, reports on it under a lease,
// and its final report, a cancel, the reaper or the node's next hello ends
// it. Every change is one transaction that also moves the Task.

// CreateDispatch starts an attempt at a ready Task: it continues the Task's
// open Conversation when spec.Continue is set, or opens a new one on the given
// node, worktree, runtime and account. A Conversation is continued only when
// its last Dispatch ended with a first-hand report; one that was interrupted
// is closed, and the next Dispatch carries the recovery note.
func (s *Service) CreateDispatch(ctx context.Context, taskID string, spec DispatchSpec) (Dispatch, error) {
	id := s.newID("dsp")

	err := s.writeWithVPA(ctx, func(q *store.Queries, now int64, p *placement) error {
		task, err := q.GetTask(ctx, taskID)
		if err != nil {
			return notFound(err, "task", taskID)
		}

		r, err := resolve(ctx, q, task)
		if err != nil {
			return err
		}

		run, err := q.GetRun(ctx, task.RunID)
		if err != nil {
			return notFound(err, "run", task.RunID)
		}

		left, err := nodesHandedOverFrom(ctx, q, task.ID)
		if err != nil {
			return err
		}

		host := hostOf(run, task)
		host.left = left[task.ID]

		return s.createDispatch(ctx, q, now, id, task, run, host, spec, p, r)
	})
	if err != nil {
		return Dispatch{}, fmt.Errorf("creating a dispatch: %w", err)
	}

	return s.GetDispatch(ctx, id)
}

// createDispatch is CreateDispatch inside its transaction, shared with the
// scheduler. The node and the account must be able to take it now. host is what the Task's work needs of its node.
func (s *Service) createDispatch(ctx context.Context, q *store.Queries, now int64, id string, task store.Task,
	run store.Run, host where, spec DispatchSpec, p *placement, r resolved,
) error {
	r = p.sized(r, host)
	until := p.gatewayCoolingUntil(r)

	switch {
	case RunStatus(run.Status) != RunOpen:
		return fmt.Errorf("%w: run %s is %s", ErrConflict, run.ID, run.Status)
	case TaskStatus(task.Status) != TaskReady:
		return fmt.Errorf("%w: task %s is %s, not ready", ErrConflict, task.ID, task.Status)
	case task.NotBefore.Valid && task.NotBefore.Int64 > now:
		return fmt.Errorf("%w: task %s waits until %s", ErrConflict, task.ID, millis(task.NotBefore.Int64))
	case until != 0:
		return fmt.Errorf("%w: gateway model %s waits until %s", ErrCoolingDown, r.model, millis(until))
	case profilestore.GatewayOnly(r.runtime) && !r.gateway:
		return fmt.Errorf("%w: task %s: %s", ErrInvalid, task.ID, profilestore.NeedsGatewayMessage) // issue #381
	case r.moved && spec.Continue:
		// The routing moved the Task to another entry: its Conversation is of the model it left (issue #1446).
		return fmt.Errorf("%w: task %s moved to %s: it needs a new conversation", ErrInvalid, task.ID, r.model)
	case len(r.chain) > 0 && !spec.Continue && r.runtime != spec.Runtime:
		return fmt.Errorf("%w: role routing selected runtime %s", ErrInvalid, r.runtime)
	}

	// The group the Dispatch counts in (issue #660); its guarantee orders the
	// scheduler's pass and limits nothing (issue #731).
	group, _, err := runGroup(ctx, q, task.RunID)
	if err != nil {
		return err
	}

	conv, node, recovery, req, err := s.conversationFor(ctx, q, now, task, spec, p, host.asking(r), r.model)
	if err != nil {
		return err
	}

	gate, err := answeredGateBefore(ctx, q, task.ID)
	if err != nil {
		return err
	}
	last, err := q.LastDispatchOfTask(ctx, task.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if last.DeclinedLowDisk == 1 && last.ConversationID == conv {
		r.handoff = last.Handoff == 1
	}
	// A recovery Dispatch that never started leaves the attempt before it to recover from (issues #2955, #2970).
	recovery = recovery || (last.Recovery == 1 && !last.StartedAt.Valid)
	if last.ResumeFailed == 1 && last.NodeID == node {
		r.handoff = true
	}
	if last.ConversationID != conv && last.NodeID == node && startupRateLimited(last) {
		// A follow-up turn refused at startup on a live Conversation hands off in the same worktree to preserve
		// prior work (issue #2866).
		r.handoff = true
	}
	if last.ID != "" && last.NodeID != node {
		// A new Conversation on another node starts in a fresh worktree, not a same-worktree hand-off (issue #2357).
		r.handoff = false
	}

	followUp, err := pendingFollowUp(ctx, q, task.ID)
	if err != nil {
		return err
	}

	chainSource := ""
	var chainEntry sql.NullInt64
	if len(r.chain) > 0 {
		if chainSource, err = recordedChain(ctx, q, r.chain, r.chainIndex); err != nil {
			return err
		}
		chainEntry = sql.NullInt64{Int64: int64(r.chainIndex + 1), Valid: true}
	}
	leftModel, leftReason, err := p.leftModel(ctx, q, task, last, r)
	if err != nil {
		return err
	}
	if err := q.InsertDispatch(ctx, store.InsertDispatchParams{
		ID: id, TaskID: task.ID, ConversationID: conv, NodeID: node, Recovery: boolInt(recovery),
		GateQuestionID: nullString(gate), FollowUpID: nullString(followUp),
		Model: nullString(r.model), Effort: nullString(r.effort),
		ProfileVersionID: nullString(r.versionID), FallbackFor: nullString(r.fallbackFor),
		FallbackUntil: sql.NullInt64{Int64: r.fallbackUntil, Valid: r.fallbackFor != ""},
		Handoff:       boolInt(r.handoff), CpuMillis: req.cpuMillis, MemoryBytes: req.memoryBytes, Now: now,
		MemoryMaxBytes: nullPositive(p.memoryMax(node, r.learnedMax)), RoleChain: chainSource, ChainEntry: chainEntry,
		LeftModel: leftModel, LeftReason: leftReason,
	}); err != nil {
		return fmt.Errorf("inserting dispatch: %w", err)
	}

	if err := s.recordSkills(ctx, q, id, r.versionID, run); err != nil {
		return err
	}

	p.take(node, group, req)

	if task.WaitingReason.Valid {
		if err := q.SetTaskWaitingReason(ctx, store.SetTaskWaitingReasonParams{ID: task.ID}); err != nil {
			return fmt.Errorf("clearing why task %s waited: %w", task.ID, err)
		}
	}

	created := map[string]any{
		"conversation_id": conv, "recovery": recovery, "gate_question_id": gate, "fallback_for": r.fallbackFor,
		"handoff": r.handoff, "follow_up_id": followUp,
	}
	if r.handoffReason != "" && len(r.chain) > 0 {
		created["chain_handoff"] = map[string]any{
			"from": r.handoffFrom, "to": entryName(r.chain[r.chainIndex]), "reason": r.handoffReason,
		}
	}
	if leftModel != "" {
		created["left_model"], created["left_reason"] = leftModel, leftReason
	}
	if err := emit(ctx, q, now, event{
		kind: EventDispatchCreated, run: task.RunID, task: task.ID, dispatch: id, node: node,
		payload: created,
	}); err != nil {
		return err
	}

	return transitionTask(ctx, q, now, task.ID, TaskRunning, BlockedNone, "")
}

// openConversation returns the Task's latest Conversation and whether it is open.
func openConversation(ctx context.Context, q *store.Queries, taskID string) (store.Conversation, bool, error) {
	latest, err := q.LatestConversationOfTask(ctx, taskID)
	if errors.Is(err, sql.ErrNoRows) {
		return store.Conversation{}, false, nil
	}

	if err != nil {
		return store.Conversation{}, false, fmt.Errorf("reading the conversation of task %s: %w", taskID, err)
	}

	return latest, ConversationStatus(latest.Status) == ConversationOpen, nil
}

// conversationFor returns the Conversation a new Dispatch runs in, its node,
// and whether the worker must be told the previous attempt was interrupted.
// The node and the account are checked against the placement snapshot.
func (s *Service) conversationFor(ctx context.Context, q *store.Queries, now int64, task store.Task,
	spec DispatchSpec, p *placement, host where, model string,
) (string, string, bool, request, error) {
	latest, open, err := openConversation(ctx, q, task.ID)
	if err != nil {
		return "", "", false, request{}, err
	}

	hasLatest := latest.ID != ""

	if spec.Continue {
		if !open {
			return "", "", false, request{}, fmt.Errorf("%w: task %s has no open conversation to continue", ErrConflict, task.ID)
		}

		if spec.NodeID != "" && spec.NodeID != latest.NodeID {
			return "", "", false, request{}, fmt.Errorf(
				"%w: conversation %s is on node %s", ErrInvalid, latest.ID, latest.NodeID,
			)
		}

		host = p.onNode(latest.NodeID, host)
		if err := p.checkNode(latest.NodeID, latest.Runtime, host); err != nil {
			return "", "", false, request{}, err
		}

		if err := p.checkAccountForModel(latest.Runtime, latest.AccountRef, model); err != nil {
			return "", "", false, request{}, err
		}

		p.hold(latest.Runtime, latest.AccountRef)

		return latest.ID, latest.NodeID, false, host.req, nil
	}

	if spec.NodeID == "" || spec.Worktree == "" || spec.Runtime == "" || spec.AccountRef == "" {
		return "", "", false, request{}, fmt.Errorf(
			"%w: a new conversation needs a node, worktree, runtime and account", ErrInvalid,
		)
	}

	if host.node != "" && spec.NodeID != host.node {
		return "", "", false, request{}, fmt.Errorf("%w: task %s runs only on node %s", ErrInvalid, task.ID, host.node)
	}
	if host.left[spec.NodeID] {
		return "", "", false, request{}, fmt.Errorf("%w: task %s was handed over from node %s, which was silent; it "+
			"starts on another node first", ErrInvalid, task.ID, spec.NodeID)
	}
	if n, ok := p.nodes[spec.NodeID]; ok && !n.chooses(host) {
		return "", "", false, request{}, fmt.Errorf("%w: node %s takes only work that names it", ErrInvalid, n.row.Name)
	}

	if hasLatest && spec.NodeID == latest.NodeID && spec.Worktree == latest.Worktree {
		host = p.onNode(spec.NodeID, host)
	}
	if err := p.checkNode(spec.NodeID, spec.Runtime, host); err != nil {
		return "", "", false, request{}, err
	}
	root := p.nodes[spec.NodeID].row.WorktreeRoot.String
	if err := checkManagedWorktree(root, spec.Worktree, task.RunID, task.ID); err != nil {
		return "", "", false, request{}, err
	}

	if err := p.checkAccountForModel(spec.Runtime, spec.AccountRef, model); err != nil {
		return "", "", false, request{}, err
	}

	p.hold(spec.Runtime, spec.AccountRef)

	if open {
		if err := closeConversation(ctx, q, now, latest.ID, CloseSuperseded); err != nil {
			return "", "", false, request{}, err
		}
	}

	id := s.newID("cnv")
	if err := q.InsertConversation(ctx, store.InsertConversationParams{
		ID: id, TaskID: task.ID, NodeID: spec.NodeID, Worktree: spec.Worktree, Runtime: spec.Runtime,
		AccountRef: spec.AccountRef, Now: now,
	}); err != nil {
		return "", "", false, request{}, fmt.Errorf("inserting conversation: %w", err)
	}

	recovery := hasLatest && CloseReason(latest.CloseReason.String) == CloseInterrupted

	return id, spec.NodeID, recovery, host.req, nil
}

func closeConversation(ctx context.Context, q *store.Queries, now int64, id string, reason CloseReason) error {
	n, err := q.CloseConversation(ctx, store.CloseConversationParams{
		CloseReason: nullString(string(reason)), Now: now, ID: id,
	})
	if err != nil {
		return fmt.Errorf("closing conversation %s: %w", id, err)
	}

	if n != 1 {
		return nil
	}

	conv, err := q.GetConversation(ctx, id)
	if err != nil {
		return notFound(err, "conversation", id)
	}

	task, err := q.GetTask(ctx, conv.TaskID)
	if err != nil {
		return notFound(err, "task", conv.TaskID)
	}

	return emit(ctx, q, now, event{
		kind: EventConversationClosed, run: task.RunID, task: task.ID, node: conv.NodeID,
		payload: map[string]any{"conversation_id": id, "reason": string(reason)},
	})
}

// AcceptDispatch is a node taking a queued Dispatch. It succeeds only before
// QueueTimeout has passed; each accept starts a new epoch and a lease.
func (s *Service) AcceptDispatch(ctx context.Context, call NodeCall) (Accepted, error) {
	return nodeCall(ctx, s, call, "accept", nil, func(q *store.Queries, now int64, d store.Dispatch) (Accepted, error) {
		lease := now + LeaseDuration.Milliseconds()

		n, err := q.AcceptDispatch(ctx, store.AcceptDispatchParams{
			Now: now, LeaseExpiresAt: lease, ID: d.ID, NodeID: call.NodeID,
			QueuedAfter: now - QueueTimeout.Milliseconds(),
		})
		if err != nil {
			return Accepted{}, fmt.Errorf("accepting dispatch %s: %w", d.ID, err)
		}

		if n != 1 {
			return Accepted{}, fmt.Errorf("%w: dispatch %s is %s or expired", ErrConflict, d.ID, d.Status)
		}

		if err := emitDispatchStatus(ctx, q, now, d, DispatchStarting, map[string]any{"epoch": d.Epoch + 1}); err != nil {
			return Accepted{}, err
		}

		return accepted(ctx, q, d, int(d.Epoch)+1, lease)
	})
}

// accepted is what a node learns when it takes a Dispatch: the epoch it holds it at and
// lease, the Conversation's CLI session, whether the worker gets the recovery
// note, the follow-up it is asked (issue #666), and the answered Gate it
// resumes from.
func accepted(ctx context.Context, q *store.Queries, d store.Dispatch, epoch int, lease int64) (Accepted, error) {
	conv, err := q.GetConversation(ctx, d.ConversationID)
	if err != nil {
		return Accepted{}, notFound(err, "conversation", d.ConversationID)
	}

	out := Accepted{
		Epoch: epoch, LeaseExpiresAt: millis(lease), Recovery: d.Recovery == 1,
		CLISessionRef: conv.CliSessionRef.String,
	}

	if d.FollowUpID.Valid {
		f, err := q.GetFollowUp(ctx, d.FollowUpID.String)
		if err != nil {
			return Accepted{}, notFound(err, "follow-up", d.FollowUpID.String)
		}

		out.FollowUp = f.Note
	}

	if !d.GateQuestionID.Valid {
		return out, nil
	}

	row, err := q.GetQuestion(ctx, d.GateQuestionID.String)
	if err != nil {
		return Accepted{}, notFound(err, "question", d.GateQuestionID.String)
	}

	gate, err := questionFromRow(row)
	if err != nil {
		return Accepted{}, err
	}

	out.Gate = &gate

	return out, nil
}

// answeredGateBefore returns the answered Gate a new Dispatch of the Task
// resumes from: the Gate raised by the Task's last Dispatch, when that one
// ended gated (Orca puts the resolved gate in the next Dispatch's preamble).
func answeredGateBefore(ctx context.Context, q *store.Queries, taskID string) (string, error) {
	last, err := q.LastDispatchOfTask(ctx, taskID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}

	if err != nil {
		return "", fmt.Errorf("reading the last dispatch of %s: %w", taskID, err)
	}

	if last.DeclinedLowDisk == 1 {
		return last.GateQuestionID.String, nil
	}
	if DispatchStatus(last.Status) != DispatchGated {
		return "", nil
	}

	gate, err := q.GateOfDispatch(ctx, last.ID)
	if err != nil {
		return "", notFound(err, "gate of dispatch", last.ID)
	}

	if QuestionStatus(gate.Status) != QuestionAnswered {
		return "", nil
	}

	return gate.ID, nil
}

// Heartbeat renews the lease of a live Dispatch. A lease that has run out is
// never renewed: the Dispatch is, or is about to be, unknown. The reply tells
// the node when a stop was requested; that first reply acknowledges the stop.
func (s *Service) Heartbeat(ctx context.Context, call NodeCall) (Beat, error) {
	var alert WorkerLostAlert
	// What the beat is told of a silent node is true only now, so it stays out of the receipt (issue #2929).
	var release string
	if !s.silent.on {
		release = s.silent.answer(call.DispatchID, call.Epoch)
	}

	beat, err := nodeCall(ctx, s, call, "heartbeat", nil,
		func(q *store.Queries, now int64, d store.Dispatch) (Beat, error) {
			if err := checkEpoch(d, call); err != nil {
				return Beat{}, err
			}

			lease := now + LeaseDuration.Milliseconds()

			n, err := q.RenewLease(ctx, store.RenewLeaseParams{Now: now, LeaseExpiresAt: lease, ID: d.ID, Epoch: d.Epoch})
			if err != nil {
				return Beat{}, fmt.Errorf("renewing the lease of %s: %w", d.ID, err)
			}

			if n != 1 {
				return Beat{}, fmt.Errorf("%w: dispatch %s is %s or its lease ran out", ErrConflict, d.ID, d.Status)
			}

			if call.BackgroundWork && DispatchStatus(d.Status) == DispatchRunning {
				if _, err := q.MarkProgress(ctx, store.MarkProgressParams{Now: now, ID: d.ID, Epoch: d.Epoch}); err != nil {
					return Beat{}, fmt.Errorf("recording background work progress of %s: %w", d.ID, err)
				}
			}

			var told bool
			alert, told, err = recordWorkerLost(ctx, q, now, d, call)
			if err != nil {
				return Beat{}, err
			}

			if !told {
				alert = WorkerLostAlert{}
			}

			rows, err := q.ListUndeliveredAnswers(ctx, d.ID)
			if err != nil {
				return Beat{}, fmt.Errorf("reading the answers for %s: %w", d.ID, err)
			}

			answers := make([]Question, 0, len(rows))

			for _, r := range rows {
				question, err := questionFromRow(r)
				if err != nil {
					return Beat{}, err
				}

				answers = append(answers, question)
			}

			var messages []DispatchMessage
			if DispatchStatus(d.Status) == DispatchRunning {
				msgRows, err := q.ListUndeliveredMessagesOfDispatch(ctx, nullString(d.ID))
				if err != nil {
					return Beat{}, fmt.Errorf("reading the messages for %s: %w", d.ID, err)
				}

				messages = make([]DispatchMessage, 0, len(msgRows))
				for _, mr := range msgRows {
					messages = append(messages, dispatchMessageFromRow(mr))
				}
			}

			release = s.silent.answer(d.ID, int(d.Epoch))

			return Beat{
				LeaseExpiresAt: millis(lease), Answers: answers, Messages: messages,
				// A stop that was not confirmed in time is asked again with every beat until it is (issue #1548; Omnara
				// sends an accepted terminate the daemon has not applied again, machine_daemon_reconciliation_store.go:650-656).
				StopRequested: DispatchStatus(d.Status) == DispatchStopping || DispatchStatus(d.Status) == DispatchStopUnknown,
			}, nil
		})
	if err == nil {
		s.tellWorkerLost(ctx, alert)
		s.silent.state(call, release)
		beat.SilentRelease = release
	}

	return beat, err
}

// ReportStarted is the node saying the worker's CLI is running. processRef
// identifies the process (pid and start time) for a later reattach;
// cliSessionRef is the CLI's own session id, kept on the Conversation.
func (s *Service) ReportStarted(ctx context.Context, call NodeCall, processRef, cliSessionRef string) error {
	if processRef == "" {
		return fmt.Errorf("%w: a started report needs the process identity", ErrInvalid)
	}

	payload := []string{processRef, cliSessionRef}

	var marks []NodeMark

	err := nodeVoid(ctx, s, call, "started", payload, func(q *store.Queries, now int64, d store.Dispatch) error {
		if err := checkEpoch(d, call); err != nil {
			return err
		}

		n, err := q.MarkStarted(ctx, store.MarkStartedParams{
			Now: now, ProcessRef: nullString(processRef), ID: d.ID, Epoch: d.Epoch,
		})
		if err != nil {
			return fmt.Errorf("marking %s started: %w", d.ID, err)
		}

		if n != 1 {
			return fmt.Errorf("%w: dispatch %s is %s, not starting", ErrConflict, d.ID, d.Status)
		}

		if err := emitDispatchStatus(ctx, q, now, d, DispatchRunning, nil); err != nil {
			return err
		}

		if cliSessionRef != "" {
			if err := q.SetCLISessionRef(ctx, store.SetCLISessionRefParams{
				CliSessionRef: nullString(cliSessionRef), Now: now, ID: d.ConversationID,
			}); err != nil {
				return fmt.Errorf("recording the CLI session of %s: %w", d.ID, err)
			}
		}

		if marks, err = startProves(ctx, q, now, d); err != nil {
			return err
		}

		if err := snapshotReviewBody(ctx, q, d.TaskID); err != nil {
			return err
		}

		return recordReportedCheckpoint(ctx, q, now, d.TaskID, d.ID, call.Checkpoint)
	})
	if err == nil {
		s.tellNodeMark(ctx, marks...)
	}

	return err
}

// startProves applies what a worker that started proves (issue #2261). The node it started on starts workers: a mark
// for failed starts there clears (Kubernetes lifts a taint once its condition no longer holds,
// node_lifecycle_controller.go:590-595). The Task's starts that failed on other nodes since it last started were
// those nodes' fault, not the Task's: they are taken back from its breaker (a Kubernetes Job does not count a failure
// that is not the workload's, job_controller.go:1267-1269), and a node where StartFailuresBeforeUnavailable Tasks in a
// row failed this way is marked (Spark's HealthTracker counts only failures of task sets that then succeeded,
// HealthTracker.scala:264-286). It returns what the owner is told.
func startProves(ctx context.Context, q *store.Queries, now int64, d store.Dispatch) ([]NodeMark, error) {
	var marks []NodeMark

	cleared, err := startFailedMark(ctx, q, d.NodeID, ClearedByStart)
	if err != nil {
		return nil, err
	}

	if cleared.NodeID != "" {
		if _, err := q.ClearNodeStartFailedMark(ctx, store.ClearNodeStartFailedMarkParams{
			Now: now, ID: d.NodeID,
		}); err != nil {
			return nil, fmt.Errorf("clearing the mark of node %s: %w", d.NodeID, err)
		}

		marks = append(marks, cleared)
	}

	failed, err := q.FailedStartsOnOtherNodes(ctx, store.FailedStartsOnOtherNodesParams{
		TaskID: d.TaskID, NodeID: d.NodeID, ID: d.ID,
	})
	if err != nil {
		return nil, fmt.Errorf("reading the failed starts of task %s: %w", d.TaskID, err)
	}

	if len(failed) == 0 {
		return marks, nil
	}

	if err := q.TakeBackTaskFailures(ctx, store.TakeBackTaskFailuresParams{
		N: int64(len(failed)), ID: d.TaskID,
	}); err != nil {
		return nil, fmt.Errorf("taking back the failed starts of task %s: %w", d.TaskID, err)
	}

	seen := map[string]bool{}
	for _, f := range failed {
		if seen[f.NodeID] {
			continue
		}

		seen[f.NodeID] = true

		m, err := markIfStartsFail(ctx, q, now, f.NodeID)
		if err != nil {
			return nil, err
		}

		if m.NodeID != "" {
			marks = append(marks, m)
		}
	}

	return marks, nil
}

// markIfStartsFail marks the node unavailable when StartFailuresBeforeUnavailable Tasks in a row, with no worker
// starting there in between, failed to start on it and then started elsewhere; zero when it is not newly marked.
func markIfStartsFail(ctx context.Context, q *store.Queries, now int64, nodeID string) (NodeMark, error) {
	row, err := q.CountProvenStartFailuresInARow(ctx, nodeID)
	if err != nil {
		return NodeMark{}, fmt.Errorf("counting the failed starts of node %s: %w", nodeID, err)
	}

	if row < StartFailuresBeforeUnavailable {
		return NodeMark{}, nil
	}

	n, err := q.MarkNodeUnavailable(ctx, store.MarkNodeUnavailableParams{
		Now: now, Reason: nullString(string(UnavailableStartFailed)), ID: nodeID,
	})
	if err != nil {
		return NodeMark{}, fmt.Errorf("marking node %s unavailable: %w", nodeID, err)
	}

	if n != 1 {
		return NodeMark{}, nil
	}

	if err := emitEscalation(ctx, q, now, Escalation{
		Kind: EscalationNodeUnavailable, NodeID: nodeID, Reason: string(UnavailableStartFailed),
	}); err != nil {
		return NodeMark{}, err
	}

	node, err := q.GetNode(ctx, nodeID)
	if err != nil {
		return NodeMark{}, notFound(err, "node", nodeID)
	}

	m := NodeMark{NodeID: nodeID, Node: node.Name, Reason: UnavailableStartFailed, Tasks: int(row)}

	raw, err := q.LastFailedStartOfNode(ctx, nodeID)
	if err != nil {
		return NodeMark{}, fmt.Errorf("reading the last failed start of node %s: %w", nodeID, err)
	}

	var last Result
	if raw.Valid && json.Unmarshal([]byte(raw.String), &last) == nil {
		m.LastError = last.Summary
	}

	return m, nil
}

// RecordEffect records an outside effect: its intent before it happens, done
// after. A done completes the intent with the same Seq, or stands alone.
func (s *Service) RecordEffect(ctx context.Context, call NodeCall, e Effect) error {
	if e.Seq <= 0 || e.Kind == "" || e.Kind == "git_push" || (e.Phase != EffectIntent && e.Phase != EffectDone) {
		return fmt.Errorf("%w: an effect needs a positive seq, a kind and a phase", ErrInvalid)
	}

	return nodeVoid(ctx, s, call, "effect", e, func(q *store.Queries, now int64, d store.Dispatch) error {
		if err := checkEpoch(d, call); err != nil {
			return err
		}

		// Masked after the receipt's hash was taken from the effect as sent (secretmasking.go).
		e.Ref, e.Payload = s.mask.String(e.Ref), string(s.mask.JSON([]byte(e.Payload)))

		if DispatchStatus(d.Status).settled() {
			return fmt.Errorf("%w: dispatch %s is %s", ErrConflict, d.ID, d.Status)
		}

		n, err := q.RecordEffect(ctx, store.RecordEffectParams{
			DispatchID: d.ID, Seq: int64(e.Seq), Kind: e.Kind, Ref: e.Ref, Phase: string(e.Phase),
			Payload: nullString(e.Payload), Now: now,
		})
		if err != nil {
			return fmt.Errorf("recording an effect of %s: %w", d.ID, err)
		}

		if n != 1 {
			return fmt.Errorf("%w: effect %d of %s is already recorded as %s", ErrConflict, e.Seq, d.ID, e.Phase)
		}

		return nil
	})
}

// ReportStopped is the node confirming that the worker stopped after a stop
// request. Only a confirmed stop cancels the Task (Omnigent never reports a
// stop it has not confirmed).
func (s *Service) ReportStopped(ctx context.Context, call NodeCall) error {
	return nodeVoid(ctx, s, call, "stopped", nil, func(q *store.Queries, now int64, d store.Dispatch) error {
		if err := checkEpoch(d, call); err != nil {
			return err
		}

		if err := recordUsed(ctx, q, d.ID, call.Used); err != nil {
			return err
		}

		switch DispatchStatus(d.Status) {
		case DispatchCanceled:
			return nil
		case DispatchStopping, DispatchStopUnknown:
			if err := s.settleStopped(ctx, q, now, d); err != nil {
				return err
			}

			return recordReportedCheckpoint(ctx, q, now, d.TaskID, d.ID, call.Checkpoint)
		default:
			return fmt.Errorf("%w: dispatch %s is %s; no stop was requested", ErrConflict, d.ID, d.Status)
		}
	})
}

// ReportExited is the node saying the worker process exited without a final
// report. That is never a success (Orca's finished_unverified): the outcome is
// unknown until a report or the coordinator settles it. During a stop, the
// exit is the confirmation of the stop; once the stop was not confirmed in
// time (stop_unknown), only when the exit is confirmed (NodeCall.ConfirmsExits, issue #1548).
func (s *Service) ReportExited(ctx context.Context, call NodeCall) error {
	return nodeVoid(ctx, s, call, "exited", nil, func(q *store.Queries, now int64, d store.Dispatch) error {
		if err := checkEpoch(d, call); err != nil {
			return err
		}

		if err := recordUsed(ctx, q, d.ID, call.Used); err != nil {
			return err
		}

		switch DispatchStatus(d.Status) {
		case DispatchStopping:
			if err := s.settleStopped(ctx, q, now, d); err != nil {
				return err
			}

			return recordReportedCheckpoint(ctx, q, now, d.TaskID, d.ID, call.Checkpoint)
		case DispatchStopUnknown:
			// A stop that was not confirmed in time is confirmed only by an exit that is (issue #1548, N2): an exit an
			// earlier release queued may be one it assumed.
			if !call.ConfirmsExits {
				return fmt.Errorf("%w: dispatch %s is %s, and this exit is not confirmed",
					ErrConflict, d.ID, d.Status)
			}

			if err := s.settleStopped(ctx, q, now, d); err != nil {
				return err
			}

			return recordReportedCheckpoint(ctx, q, now, d.TaskID, d.ID, call.Checkpoint)
		case DispatchStarting, DispatchRunning:
			if err := markUnknown(ctx, q, now, d, DispatchUnknown, UnknownExitedUnreported); err != nil {
				return err
			}

			return recordReportedCheckpoint(ctx, q, now, d.TaskID, d.ID, call.Checkpoint)
		default:
			return fmt.Errorf("%w: dispatch %s is %s", ErrConflict, d.ID, d.Status)
		}
	})
}

// A Dispatch's stop_reason when the reaper stops its worker for making no progress (issue #2956). A cancel asked
// meanwhile takes its place, as the Task then ends canceled whatever the class.
const (
	// stopFirstPrompt: none since it started, for WorkerErrorFirstProgress.
	stopFirstPrompt = "first_prompt_timeout"
	// stopNoProgress: none for ZombieNoProgressAfter.
	stopNoProgress = "no_progress_timeout"
)

// stoppedForNoProgress reports whether the reaper asked for the Dispatch's stop.
func stoppedForNoProgress(d store.Dispatch) bool {
	return d.StopReason.String == stopFirstPrompt || d.StopReason.String == stopNoProgress
}

// settleStopped ends a Dispatch whose stop was confirmed: canceled, or failed
// with its reason when the control plane stopped a worker that looped
// (issue #359; OpenMausBot ends such a node failed(stalled), reported like any
// failed turn) or made no progress (issue #2956). The session of one that made
// no progress is not resumed: its Conversation is closed, and the next worker
// gets the recovery text.
func (s *Service) settleStopped(ctx context.Context, q *store.Queries, now int64, d store.Dispatch) error {
	if !d.StalledReason.Valid {
		return s.settle(ctx, q, now, d, DispatchCanceled, FailureNone, nil, nil, true)
	}

	class := FailureWorkerError
	if d.StopReason.String == stopNoProgress {
		class = FailureLost
	}

	return s.settle(ctx, q, now, d, DispatchFailed, class,
		&Result{Summary: d.StalledReason.String}, nil, !stoppedForNoProgress(d))
}

// reportable lists, per Dispatch status, the outcomes a final report may carry.
// A report from the proven epoch outranks an unknown outcome (Orca's
// worker-report-admission.ts); during a stop it confirms the stop instead
// (ReportFinished).
var reportable = map[DispatchStatus][]FailureClass{
	// Never executed: the launch failed, or the account was refused before the CLI ran.
	DispatchStarting: {FailureStartFailed, FailureNeedsAuth, FailureRateLimited},
	DispatchRunning:  {FailureNone, FailureWorkerError, FailureNeedsAuth, FailureRateLimited, FailurePolicyRefusal},
	DispatchUnknown:  {FailureNone, FailureWorkerError, FailureNeedsAuth, FailureRateLimited, FailurePolicyRefusal},
	// stop_unknown: the worker finished before it saw the stop.
	DispatchStopUnknown: {FailureNone, FailureWorkerError, FailureNeedsAuth, FailureRateLimited, FailurePolicyRefusal},
}

// ReportFinished is the worker's final report, relayed by the node. With a
// Gate, the worker ended to wait for a decision: the Dispatch ends gated and
// the Task waits for the answer. During a stop it confirms the stop. A
// settled Dispatch accepts only an identical repeat.
func (s *Service) ReportFinished(ctx context.Context, call NodeCall, o Outcome) error {
	if err := validOutcome(o); err != nil {
		return err
	}

	to := DispatchSucceeded

	switch {
	case o.Gate != nil:
		to = DispatchGated
	case o.Class != FailureNone:
		to = DispatchFailed
	}

	result, err := json.Marshal(o.Result)
	if err != nil {
		return fmt.Errorf("encoding the result: %w", err)
	}

	return nodeVoid(ctx, s, call, "finished", o, func(q *store.Queries, now int64, d store.Dispatch) error {
		if err := checkEpoch(d, call); err != nil {
			return err
		}

		if err := recordUsed(ctx, q, d.ID, call.Used); err != nil {
			return err
		}

		// Masked after the receipt's hash was taken from the outcome as sent (secretmasking.go).
		o.Result = s.maskResult(o.Result)
		if o.Gate != nil {
			gate := s.maskAsk(*o.Gate)
			o.Gate = &gate
		}

		if result, err = json.Marshal(o.Result); err != nil {
			return fmt.Errorf("encoding the result: %w", err)
		}

		// The gateway's record of a typed refusal outlives the CLI's words for it (review round 1 of PR #1423).
		class, err := refusedThroughGateway(ctx, q, d, o.Class)
		if err != nil {
			return err
		}

		o.Class = class

		st := DispatchStatus(d.Status)

		if st.settled() {
			if st == to && FailureClass(d.FailureClass.String) == o.Class && d.Result.String == string(result) {
				return nil
			}

			return fmt.Errorf("%w: dispatch %s already ended as %s", ErrConflict, d.ID, d.Status)
		}

		// A stop in flight mutes the worker's report, and the worker having ended confirms the stop, as an exit
		// does (ReportExited; Orca's workerReportRefusal and observeWorkerEnd's settleWorkerStop): the Task is
		// canceled, or fails with the reason the control plane stopped it for and runs again by its class (issue #1496).
		if st == DispatchStopping {
			if err := s.settleStopped(ctx, q, now, d); err != nil {
				return err
			}

			return recordReportedCheckpoint(ctx, q, now, d.TaskID, d.ID, call.Checkpoint)
		}

		if !slices.Contains(reportable[st], o.Class) {
			return fmt.Errorf("%w: dispatch %s is %s and cannot end as %q", ErrConflict, d.ID, d.Status, o.Class)
		}

		if o.Gate != nil {
			if err := s.settleGated(ctx, q, now, d, o); err != nil {
				return err
			}

			return recordReportedCheckpoint(ctx, q, now, d.TaskID, d.ID, call.Checkpoint)
		}

		if o.ResumeFailed && o.Class == FailureWorkerError {
			if err := q.MarkDispatchResumeFailed(ctx, store.MarkDispatchResumeFailedParams{Now: now, ID: d.ID}); err != nil {
				return fmt.Errorf("marking resume failure on %s: %w", d.ID, err)
			}

			d.ResumeFailed = 1
		}

		if err := s.settle(ctx, q, now, d, to, o.Class, &o.Result, o.ResetsAt, true); err != nil {
			return err
		}

		// A session that outgrew the window fails again when resumed (issue #1052): the next Dispatch opens a new
		// Conversation. The failure still counts toward the breaker, so a Task that overflows each time stops.
		if o.ContextOverflow && o.Class == FailureWorkerError {
			if err := closeConversation(ctx, q, now, d.ConversationID, CloseContextOverflow); err != nil {
				return err
			}
		}

		return recordReportedCheckpoint(ctx, q, now, d.TaskID, d.ID, call.Checkpoint)
	})
}

func validOutcome(o Outcome) error {
	switch {
	case o.Gate != nil && o.Class != FailureNone:
		return fmt.Errorf("%w: a gate ends a dispatch without a failure", ErrInvalid)
	case o.Gate != nil:
		return validAsk(*o.Gate)
	case o.Class == FailureNone && strings.TrimSpace(o.Result.Summary) == "":
		return fmt.Errorf("%w: a success needs a summary", ErrInvalid)
	case o.Class == FailureLost:
		return fmt.Errorf("%w: only the control plane settles a dispatch as lost", ErrInvalid)
	case o.Result.CoolingCode != "" && o.Class != FailureRateLimited:
		return fmt.Errorf("%w: only a rate_limited dispatch names why its account cools", ErrInvalid)
	case !slices.Contains([]string{"", CoolingRateLimit, CoolingUsageLimit, CoolingAuth}, o.Result.CoolingCode):
		return fmt.Errorf("%w: unknown cooling code %q", ErrInvalid, o.Result.CoolingCode)
	default:
		return nil
	}
}

// settleGated ends a Dispatch whose worker stopped to wait for a decision,
// and opens the Gate: the Task is blocked until it is answered, and the next
// Dispatch resumes the Conversation with the answer (Orca's createGate). A
// Task whose cancel was requested is canceled instead.
func (s *Service) settleGated(ctx context.Context, q *store.Queries, now int64, d store.Dispatch, o Outcome) error {
	if err := s.settle(ctx, q, now, d, DispatchGated, FailureNone, &o.Result, nil, true); err != nil {
		return err
	}

	task, err := q.GetTask(ctx, d.TaskID)
	if err != nil {
		return notFound(err, "task", d.TaskID)
	}

	if TaskStatus(task.Status).terminal() {
		return nil
	}

	// Refusing the report itself would leave the Dispatch without an end, as its node forgets a refused one, and the
	// review would run again.
	if outside, err := isOutsideReview(ctx, q, task.ID); err != nil {
		return err
	} else if outside {
		return failTask(ctx, q, now, task.ID, "An automatic review may not end with a question: nobody answers it.")
	}

	if _, err := s.insertQuestion(ctx, q, now, d, task, QuestionGate, *o.Gate); err != nil {
		return err
	}

	if err := transitionTask(ctx, q, now, d.TaskID, TaskBlocked, BlockedGate, ""); err != nil {
		return err
	}

	_, err = s.promoteMessagesToFollowUpTx(ctx, q, now, d)
	return err
}

// ReattachDispatch is a node that came back (a laptop that slept) proving its
// worker still runs: the same node, the same process, the epoch it last held,
// and no replacement started meanwhile (an unknown Dispatch blocks any). It
// gets a new epoch. Omnara and Coder never revive a lost attempt; Omnigent
// holds a sleeping host's turn, which suits long CLI sessions.
func (s *Service) ReattachDispatch(ctx context.Context, call NodeCall, processRef string) (Accepted, error) {
	// A reattach sent again with its receipt is answered as reattachTaken answers it, so the answer is true when it is
	// given (review round 1 of PR #1708): a lease that ran out once more since is renewed first, and a settled
	// Dispatch is refused. A receipt of a reattach whose epoch has moved on since keeps its stored answer.
	replay := func(q *store.Queries, now int64, d store.Dispatch, stored Accepted) (Accepted, error) {
		if d.Epoch != int64(call.Epoch)+1 && !DispatchStatus(d.Status).settled() {
			return stored, nil
		}

		return reattachTaken(ctx, q, now, d, call, processRef, now+LeaseDuration.Milliseconds())
	}

	return nodeCallReplay(ctx, s, call, "reattach", processRef,
		func(q *store.Queries, now int64, d store.Dispatch) (Accepted, error) {
			if DispatchStatus(d.Status) == DispatchUnknown && int64(call.Epoch) == d.Epoch {
				if summary := zombieReattachSummary(d, now); summary != "" {
					return Accepted{}, fmt.Errorf("%w: dispatch %s cannot be reattached: %s",
						ErrConflict, d.ID, summary)
				}
			}

			lease := now + LeaseDuration.Milliseconds()

			n, err := q.Reattach(ctx, store.ReattachParams{
				Now: now, LeaseExpiresAt: lease, ID: d.ID, Epoch: int64(call.Epoch), NodeID: call.NodeID,
				ProcessRef: processRef,
			})
			if err != nil {
				return Accepted{}, fmt.Errorf("reattaching %s: %w", d.ID, err)
			}

			if n != 1 {
				return reattachTaken(ctx, q, now, d, call, processRef, lease)
			}

			if err := reattached(ctx, q, now, d, d.Epoch+1); err != nil {
				return Accepted{}, err
			}

			return accepted(ctx, q, d, int(d.Epoch)+1, lease)
		}, replay)
}

// reattached tells that an unknown Dispatch runs again at epoch, and moves its Task back to running; a cancel asked
// meanwhile stops it at once.
func reattached(ctx context.Context, q *store.Queries, now int64, d store.Dispatch, epoch int64) error {
	if err := emitDispatchStatus(ctx, q, now, d, DispatchRunning,
		map[string]any{"epoch": epoch, "reattached": true}); err != nil {
		return err
	}

	task, err := q.GetTask(ctx, d.TaskID)
	if err != nil {
		return notFound(err, "task", d.TaskID)
	}

	if err := transitionTask(ctx, q, now, d.TaskID, TaskRunning, BlockedNone, ""); err != nil {
		return err
	}

	if !task.CancelRequestedAt.Valid {
		return nil
	}

	running := d
	running.Status, running.Epoch = string(DispatchRunning), epoch

	return requestStop(ctx, q, now, running)
}

// reattachTaken answers a reattach the conditional update did not match: one the control plane already took, sent
// again because its answer was lost, its receipt was trimmed, or a node of a release before #1498 queued two (issue
// #1546). The same node, the same process and the epoch the taken reattach left, on a Dispatch still started, get the
// answer the first one got and a renewed lease, and nothing is told again. Only a reattach raises a started
// Dispatch's epoch from 1 on, so that epoch is the one this reattach would have made. A lease that ran out once more since
// (unknown, lease_lost, at that epoch) is restored first: the Dispatch runs again at that epoch, as the answer says
// (review round 1 of PR #1708). Accepted is never answered when nothing was renewed. Anything else is refused. Temporal answers
// a start repeated with its RequestId with the stored answer, the id kept with the entity
// (recordactivitytaskstarted/api.go:152-172); Omnara answers a claim by the committed state
// (machine_daemon_reconciliation_store.go:356-428).
func reattachTaken(ctx context.Context, q *store.Queries, now int64, d store.Dispatch, call NodeCall,
	processRef string, lease int64,
) (Accepted, error) {
	st := DispatchStatus(d.Status)

	// The accept made epoch 1, not a reattach, so one that names an epoch before it was never taken (issue #3101).
	if call.Epoch < 1 || d.NodeID != call.NodeID || d.Epoch != int64(call.Epoch)+1 || !d.ProcessRef.Valid ||
		d.ProcessRef.String != processRef || st.settled() || st == DispatchQueued || st == DispatchStarting {
		return Accepted{}, fmt.Errorf("%w: dispatch %s cannot be reattached (%s, epoch %d)",
			ErrConflict, d.ID, d.Status, d.Epoch)
	}

	refused := fmt.Errorf("%w: dispatch %s cannot be reattached (%s, epoch %d)", ErrConflict, d.ID, d.Status, d.Epoch)

	if st == DispatchUnknown {
		n, err := q.RestoreReattached(ctx, store.RestoreReattachedParams{
			Now: now, LeaseExpiresAt: lease, ID: d.ID, Epoch: d.Epoch, NodeID: call.NodeID, ProcessRef: processRef,
		})
		if err != nil {
			return Accepted{}, fmt.Errorf("restoring reattached dispatch %s: %w", d.ID, err)
		}

		if n != 1 {
			return Accepted{}, refused
		}

		if err := reattached(ctx, q, now, d, d.Epoch); err != nil {
			return Accepted{}, err
		}

		return accepted(ctx, q, d, int(d.Epoch), lease)
	}

	n, err := q.RetainLease(ctx, store.RetainLeaseParams{Now: now, LeaseExpiresAt: lease, ID: d.ID, Epoch: d.Epoch})
	if err != nil {
		return Accepted{}, fmt.Errorf("renewing the lease of reattached dispatch %s: %w", d.ID, err)
	}

	if n != 1 {
		return Accepted{}, refused
	}

	return accepted(ctx, q, d, int(d.Epoch), lease)
}

// settle ends a Dispatch and moves its Task in the same transaction. A Task
// whose cancel was requested is canceled whatever the outcome. firstHand is
// false when the coordinator decided instead of the worker; the Conversation
// is then closed, and the next Dispatch starts fresh with the recovery note.
func (s *Service) settle(ctx context.Context, q *store.Queries, now int64, d store.Dispatch,
	to DispatchStatus, class FailureClass, result *Result, resetsAt *time.Time, firstHand bool,
) error {
	conv, err := q.GetConversation(ctx, d.ConversationID)
	if err != nil {
		return notFound(err, "conversation", d.ConversationID)
	}
	var knownGatewayReset bool
	var gatewayWords string
	if class == FailureRateLimited && conv.AccountRef == profilestore.GatewayAccountRef {
		resetsAt, gatewayWords, knownGatewayReset, err = gatewayReset(ctx, q, now, d, conv)
		if err != nil {
			return err
		}
	}

	encoded := sql.NullString{}

	if result != nil {
		b, err := json.Marshal(result)
		if err != nil {
			return fmt.Errorf("encoding the result: %w", err)
		}

		encoded = sql.NullString{String: string(b), Valid: true}
	}

	from := dispatchFrom(to)
	if to == DispatchExpired && d.DeclinedLowDisk == 1 {
		from = append(from, string(DispatchStarting))
	}
	n, err := q.SettleDispatch(ctx, store.SettleDispatchParams{
		Now: now, ToStatus: string(to), FailureClass: nullString(string(class)), Result: encoded,
		ResetsAt: nullMillis(resetsAt), ID: d.ID, FromStatuses: from,
	})
	if err != nil {
		return fmt.Errorf("moving dispatch %s to %s: %w", d.ID, to, err)
	}

	if n != 1 {
		return fmt.Errorf("%w: dispatch %s is %s, cannot become %s", ErrConflict, d.ID, d.Status, to)
	}

	if err := emitDispatchStatus(ctx, q, now, d, to, map[string]any{"class": string(class)}); err != nil {
		return err
	}

	if err := recordDispatchUsage(ctx, q, now, d.ID); err != nil {
		return err
	}

	// A refusal tells the owner once, as it blocks its Task (refusalBlocks), and a login each time (loginRefused),
	// never as a repeated failure.
	if to == DispatchFailed && class != FailurePolicyRefusal && class != FailureNeedsAuth {
		if err := raiseRepeatedFailure(ctx, q, now, d); err != nil {
			return err
		}
	}

	// The worker no longer waits for anything (Orca's closeQuestionsForDispatch on every settlement).
	closed, err := q.CancelOpenWaitQuestionsOfDispatch(ctx, store.CancelOpenWaitQuestionsOfDispatchParams{
		Now: now, DispatchID: d.ID,
	})
	if err != nil {
		return fmt.Errorf("closing the questions of %s: %w", d.ID, err)
	}

	for _, c := range closed {
		if err := emitQuestion(ctx, q, now, EventQuestionCanceled,
			questionRef{id: c.ID, task: c.TaskID, run: c.RunID, dispatch: c.DispatchID},
			map[string]any{"mode": c.Mode, "reason": "dispatch_ended"}); err != nil {
			return err
		}
	}

	neverStarted := false
	switch {
	case !firstHand:
		err = closeConversation(ctx, q, now, conv.ID, CloseInterrupted)
	case to == DispatchExpired && !conv.CliSessionRef.Valid && d.DeclinedLowDisk == 0:
		err = closeConversation(ctx, q, now, conv.ID, CloseNeverStarted)
		neverStarted = true
	// A first Dispatch whose worker never started leaves the node, as a low-disk decline does: its Conversation holds
	// no work, so the retry is placed anew (issue #2261; Nomad replaces a failed allocation, generic_sched.go:892).
	// A start refused for the model or provider (FailureRateLimited before Started, issue #2866; FailureNeedsAuth,
	// issue #2895) closes the unstarted
	// Conversation too so placement moves on to another account or the next routing entry.
	case (d.DeclinedLowDisk == 1 ||
		(to == DispatchFailed && (class == FailureStartFailed || class == FailureRateLimited ||
			class == FailureNeedsAuth))) &&
		!conv.CliSessionRef.Valid && d.Recovery == 0 && d.Handoff == 0 &&
		!d.GateQuestionID.Valid && !d.FollowUpID.Valid:
		var accepted bool
		accepted, err = q.ConversationHadAnotherAccept(ctx, store.ConversationHadAnotherAcceptParams{
			ConversationID: conv.ID, ID: d.ID,
		})
		if err == nil && !accepted && ConversationStatus(conv.Status) == ConversationOpen {
			err = closeConversation(ctx, q, now, conv.ID, CloseNeverStarted)
			neverStarted = true
		}
	}

	if err != nil {
		return err
	}

	task, err := q.GetTask(ctx, d.TaskID)
	if err != nil {
		return notFound(err, "task", d.TaskID)
	}

	// A cancel, and the control plane's stop of a loop or of no progress, give the next worker no message of this one.
	if task.CancelRequestedAt.Valid || (to == DispatchFailed && d.StalledReason.Valid) {
		if err := q.SupersedePendingMessagesOfDispatch(ctx, nullString(d.ID)); err != nil {
			return fmt.Errorf("superseding pending messages of %s: %w", d.ID, err)
		}
	}

	if task.CancelRequestedAt.Valid {
		return cancelNow(ctx, q, now, d.TaskID, causeOfStop(d.StopReason.String))
	}
	if to == DispatchFailed && knownGatewayReset && resetsAt.UnixMilli() > now {
		if err := recordTaskWait(ctx, q, task, strings.Join(append(
			[]string{gatewayCoolingReason(d.Model.String, resetsAt.UnixMilli())},
			waitCause(task, d.Model.String, gatewayWords)...), "\n")); err != nil {
			return err
		}
	}

	return s.afterSettle(ctx, q, now, d, conv, to, class, result, resetsAt, neverStarted)
}

// afterSettle moves the Task once its Dispatch ended, by failure class.
func (s *Service) afterSettle(ctx context.Context, q *store.Queries, now int64, d store.Dispatch,
	conv store.Conversation, to DispatchStatus, class FailureClass, result *Result, resetsAt *time.Time,
	neverStarted bool,
) error {
	if class == FailureLost && result != nil && result.Summary == summarySilentHandover {
		if failed, err := silencesUsed(ctx, q, now, d.TaskID); err != nil || failed {
			return err
		}
	}

	if ended, err := s.attemptsUsed(ctx, q, now, d, conv, to, class, result, resetsAt); err != nil || ended {
		return err
	}

	switch to {
	case DispatchSucceeded:
		if err := s.completeTask(ctx, q, now, d.TaskID, result.Summary); err != nil {
			return err
		}

		// A message that arrived while the worker was finishing (or was queued with mode=follow_up) is promoted
		// atomically to a follow-up so no message is lost (issue #688).
		_, err := s.promoteMessagesToFollowUpTx(ctx, q, now, d)
		return err
	case DispatchCanceled:
		if d.StopReason.String == StopReasonSteeredRestart {
			promoted, err := s.promoteMessagesToFollowUpTx(ctx, q, now, d)
			if err != nil {
				return err
			}

			if promoted {
				return nil
			}
		}

		if err := q.SupersedePendingMessagesOfDispatch(ctx, nullString(d.ID)); err != nil {
			return fmt.Errorf("superseding pending messages of %s: %w", d.ID, err)
		}

		return cancelNow(ctx, q, now, d.TaskID, causeOfStop(d.StopReason.String))
	case DispatchGated:
		// settleGated opens the Gate and blocks the Task.
		return nil
	case DispatchExpired:
		return transitionTask(ctx, q, now, d.TaskID, TaskReady, BlockedNone, "")
	case DispatchAbandoned:
		return s.countFailure(ctx, q, now, d.TaskID, FailureLost)
	case DispatchFailed:
		if d.ResumeFailed == 1 && class == FailureWorkerError {
			// A resumed session failed before completing a turn (e.g. codex exec resume): close the Conversation
			// and fall back to the hand-off path in the same worktree without counting toward the breaker (issue #688).
			if err := closeConversation(ctx, q, now, d.ConversationID, CloseInterrupted); err != nil {
				return err
			}

			return transitionTask(ctx, q, now, d.TaskID, TaskReady, BlockedNone, "")
		}
	default:
		return fmt.Errorf("%w: dispatch %s cannot settle as %s", ErrConflict, d.ID, to)
	}

	switch class {
	case FailureNeedsAuth:
		return loginRefused(ctx, q, now, d, conv, result)
	case FailurePolicyRefusal:
		return refusalBlocks(ctx, q, now, d, conv, result)
	case FailureRateLimited:
		until, refused, err := restLimitedAccount(ctx, q, now, d, conv, result, resetsAt)
		if err != nil {
			return err
		}

		// A Task a backup may take over is not held until the reset: the
		// scheduler hands it off, or finds it waiting on its cooling account.
		task, err := q.GetTask(ctx, d.TaskID)
		if err != nil {
			return notFound(err, "task", d.TaskID)
		}

		may, err := mayHandOff(ctx, q, task, false)
		if err != nil {
			return err
		}

		// An account resting on usage_limit is left for another account of the same entry, pinned Task or last entry
		// included, unless an approved write forbids a hand-off (issue #2859).
		if !may && result != nil && result.CoolingCode == CoolingUsageLimit &&
			conv.AccountRef != "" && conv.AccountRef != profilestore.GatewayAccountRef {
			if may, err = handoffWithoutApprovedWrites(ctx, q, task.ID); err != nil {
				return err
			}
		}

		// A never-started non-gateway Dispatch (first turn or follow-up refused before ReportStarted) cooled its
		// account, so another free account of the same entry can take the Task at once without waiting for
		// not_before (issue #2866).
		dispatchUnstarted := !d.StartedAt.Valid
		freeToRetry := refused || ((neverStarted || dispatchUnstarted) && conv.AccountRef != profilestore.GatewayAccountRef)
		if !freeToRetry && (!may || (conv.AccountRef == profilestore.GatewayAccountRef && d.RoleChain == "")) {
			if err := q.SetTaskNotBefore(ctx, store.SetTaskNotBeforeParams{
				NotBefore: sql.NullInt64{Int64: until, Valid: true}, Now: now, ID: d.TaskID,
			}); err != nil {
				return fmt.Errorf("delaying task %s: %w", d.TaskID, err)
			}
		}

		return transitionTask(ctx, q, now, d.TaskID, TaskReady, BlockedNone, "")
	case FailureWorkerError:
		// The process ended without finish, or the model's run failed: the Task goes on to the next entry of its
		// chain without counting a failure, at most WorkerErrorFallbacks times, then fails (issue #1997).
		d.FailureClass = nullString(string(FailureWorkerError))
		next, exhausted, err := workerErrorFallbackAtSettle(ctx, q, d)
		if err != nil {
			return err
		}
		if next {
			return transitionTask(ctx, q, now, d.TaskID, TaskReady, BlockedNone, "")
		}
		if exhausted {
			return failTask(ctx, q, now, d.TaskID,
				fmt.Sprintf("%d fallbacks to another model failed; the last: %s", WorkerErrorFallbacks, class))
		}
		return s.countStalledFailure(ctx, q, now, d.TaskID, class)
	default:
		return s.countStalledFailure(ctx, q, now, d.TaskID, class)
	}
}

// restLimitedAccount cools the account of a Dispatch that hit a limit, on every node, until its reset, and takes one its
// vendor refused for good out of use. until is when it is free again; refused whether it was taken out.
func restLimitedAccount(ctx context.Context, q *store.Queries, now int64, d store.Dispatch, conv store.Conversation,
	result *Result, resetsAt *time.Time,
) (until int64, refused bool, err error) {
	code, reason := CoolingRateLimit, string(FailureRateLimited)
	if result != nil && result.CoolingCode != "" {
		code = result.CoolingCode
	}
	// The worker's words say what the vendor refused, as sub2api keeps an account's error message
	// (backend/internal/service/ratelimit_service.go, SetError; issue #2401).
	if result != nil && strings.TrimSpace(result.Summary) != "" {
		reason = OffReason(result.Summary)
	}

	runtime, _ := accountsOf(conv.Runtime)
	until = now + coolingFor(runtime, code).Milliseconds()
	if resetsAt != nil {
		until = max(resetsAt.UnixMilli(), now)
	}

	if err := coolAccount(ctx, q, now, d.ID, conv, d.Model.String, until, code, reason); err != nil {
		return 0, false, err
	}

	// A ban is no rate limit: the one account is off until the owner turns it on, and the Task goes on at once
	// under another (accountGoneForGood), with no hold.
	refused = code == CoolingAuth && conv.AccountRef != profilestore.GatewayAccountRef
	if refused {
		if err := takeRefusedAccountOff(ctx, q, now, d, conv, reason); err != nil {
			return 0, false, err
		}
	}

	return until, refused, nil
}

// silencesUsed counts an early ending for a silent node toward the Task's NodeSilences and fails the Task at the last,
// so that a Task that takes its nodes down is handed over once (issue #2929). The hour and a hello count nothing here.
func silencesUsed(ctx context.Context, q *store.Queries, now int64, taskID string) (failed bool, err error) {
	n, err := q.RecordTaskNodeSilence(ctx, taskID)
	if err != nil {
		return false, fmt.Errorf("counting a node silence of %s: %w", taskID, err)
	}

	if n < NodeSilences {
		return false, nil
	}

	// The Task ends here, before attemptsUsed and countFailure count this ending as they do any other.
	if _, err := q.RecordTaskAttempt(ctx, taskID); err != nil {
		return false, fmt.Errorf("counting an attempt of %s: %w", taskID, err)
	}

	if _, err := q.RecordTaskFailure(ctx, store.RecordTaskFailureParams{Now: now, ID: taskID}); err != nil {
		return false, fmt.Errorf("counting a failure of %s: %w", taskID, err)
	}

	return true, failTask(ctx, q, now, taskID, "two attempts ended after node silence")
}

// attemptsUsed counts a Dispatch that ended failed or abandoned toward its Task's MaxTaskAttempts (issue #2766) and
// fails the Task at the last: a long chain walked entry by entry, each retried on its limit, does not multiply the
// calls one Task makes. The account of a limited Dispatch rests as it would otherwise. A class that blocks the Task
// rather than retrying it (a policy refusal, a login) keeps its block, so a refusal stays the owner's to reopen.
// ended is whether the Task failed here.
func (s *Service) attemptsUsed(ctx context.Context, q *store.Queries, now int64, d store.Dispatch,
	conv store.Conversation, to DispatchStatus, class FailureClass, result *Result, resetsAt *time.Time,
) (ended bool, err error) {
	if to != DispatchFailed && to != DispatchAbandoned {
		return false, nil
	}

	n, err := q.RecordTaskAttempt(ctx, d.TaskID)
	if err != nil {
		return false, fmt.Errorf("counting an attempt of %s: %w", d.TaskID, err)
	}

	if n < MaxTaskAttempts || class == FailurePolicyRefusal || class == FailureNeedsAuth {
		return false, nil
	}

	if to == DispatchFailed && class == FailureRateLimited {
		if _, _, err := restLimitedAccount(ctx, q, now, d, conv, result, resetsAt); err != nil {
			return false, err
		}
	}

	return true, failTask(ctx, q, now, d.TaskID,
		fmt.Sprintf("%d attempts in a row ended without success; the last: %s", n, or(string(class), string(to))))
}

// countStalledFailure counts a failure of the Task, or fails it when its last attempts made no successful tool call.
func (s *Service) countStalledFailure(ctx context.Context, q *store.Queries, now int64, taskID string,
	class FailureClass,
) error {
	stalled, err := stalledAttempts(ctx, q, taskID)
	if err != nil {
		return err
	}

	if stalled {
		return failTask(ctx, q, now, taskID,
			fmt.Sprintf("Stopped after %d attempts without a successful tool call", StalledAttempts))
	}

	return s.countFailure(ctx, q, now, taskID, class)
}

// stalledAttempts reports whether the Task's last StalledAttempts Dispatches
// all failed with tool results and not one of them a success (issue #359;
// OpenMausBot's two continuations without a successful tool call). A
// Dispatch without tool results says nothing either way, as OpenMausBot's
// progress-unknown execution, so it breaks the run.
func stalledAttempts(ctx context.Context, q *store.Queries, taskID string) (bool, error) {
	rows, err := q.RecentAttemptEvidence(ctx, store.RecentAttemptEvidenceParams{
		TaskID: taskID, Lim: StalledAttempts,
	})
	if err != nil {
		return false, fmt.Errorf("reading the attempts of %s: %w", taskID, err)
	}

	if len(rows) < StalledAttempts {
		return false, nil
	}

	for _, r := range rows {
		if DispatchStatus(r.Status) != DispatchFailed || r.Results == 0 || r.Ok > 0 {
			return false, nil
		}
	}

	return true, nil
}

// coolingFor is how long an account cools for a code when its worker named no reset.
func coolingFor(runtime, code string) time.Duration {
	switch code {
	case CoolingUsageLimit:
		return UsageLimitCooldown
	case CoolingAuth:
		return SuspendedCooldown
	default:
		if runtime == "antigravity" {
			return AntigravityRateLimitCooldown
		}
		return RateLimitCooldown
	}
}

// coolAccount cools an account down after a rate limit, on every node. A
// long cooldown that leaves its runtime with no free account is escalated.
// The account of a worker that signs in itself is the control plane's, under
// its own runtime: the gateway rests it too (agy, issue #1956). For Antigravity
// model/quota limits (not account-wide auth/billing), cooling is scoped to the
// model's quota group (gemini vs 3p) as in the gateway (issue #2866).
func coolAccount(ctx context.Context, q *store.Queries, now int64, dispatchID string, conv store.Conversation,
	model string, until int64, code, reason string,
) error {
	if conv.AccountRef == profilestore.GatewayAccountRef {
		return nil // the gateway cools its own accounts down
	}

	runtime, _ := accountsOf(conv.Runtime)
	group := agyquota.All
	if runtime == "antigravity" && code != CoolingAuth && code != CoolingBilling {
		group = agyquota.ForModel(model)
	}

	if group != agyquota.All {
		if err := q.UpsertGroupCooldown(ctx, store.UpsertGroupCooldownParams{
			Runtime: runtime, AccountRef: conv.AccountRef, QuotaGroup: string(group),
			Until: until, Code: code, Reason: reason,
		}); err != nil {
			return fmt.Errorf("cooling down %s/%s (%s): %w", runtime, conv.AccountRef, group, err)
		}
	} else {
		if err := q.UpsertCooldown(ctx, store.UpsertCooldownParams{
			Runtime: runtime, AccountRef: conv.AccountRef, Until: until, Code: code, Reason: reason,
		}); err != nil {
			return fmt.Errorf("cooling down %s/%s: %w", runtime, conv.AccountRef, err)
		}
	}

	after := now + AccountCoolingAlert.Milliseconds()
	if until <= after {
		return nil
	}

	var (
		free int64
		err  error
	)
	if group != agyquota.All {
		free, err = q.CountAccountsFreeAfterForGroup(ctx, store.CountAccountsFreeAfterForGroupParams{
			Runtime: runtime, After: after, QuotaGroup: string(group),
		})
	} else {
		free, err = q.CountAccountsFreeAfter(ctx, store.CountAccountsFreeAfterParams{Runtime: runtime, After: after})
	}
	if err != nil {
		return fmt.Errorf("counting free accounts of %s: %w", runtime, err)
	}

	if free > 0 {
		return nil
	}

	return emitEscalation(ctx, q, now, Escalation{
		Kind: EscalationAccountCooling, DispatchID: dispatchID, AccountRef: conv.AccountRef,
	})
}

// startupRateLimited reports whether a Dispatch settled FailureRateLimited before ReportStarted (issue #2866).
func startupRateLimited(d store.Dispatch) bool {
	return d.ID != "" && !d.StartedAt.Valid &&
		DispatchStatus(d.Status) == DispatchFailed &&
		FailureClass(d.FailureClass.String) == FailureRateLimited
}

// takeRefusedAccountOff turns off the one worker account a Dispatch's vendor refused for good (cooling code auth: a
// ban, a disabled or unverified account), with the vendor's words, as CLIProxyAPI disables an auth on a ToS violation
// until the operator turns it on (sdk/cliproxy/auth/conductor_cooldown.go, tos_violation) and sub2api stops scheduling
// an account it keeps the error of (backend/internal/service/ratelimit_service.go:980-987; issue #2401). An account the
// owner signed in again or turned on since the Dispatch began stays on; one already off keeps its cause.
func takeRefusedAccountOff(ctx context.Context, q *store.Queries, now int64, d store.Dispatch,
	conv store.Conversation, reason string,
) error {
	runtime, _ := accountsOf(conv.Runtime)

	if _, err := q.TakeAccountOffSince(ctx, store.TakeAccountOffSinceParams{
		Now: now, OffCode: nullString(OffAccountRefused), OffReason: nullString(reason), ID: conv.AccountRef,
		Runtime: runtime, Since: sql.NullInt64{Int64: d.CreatedAt, Valid: true},
	}); err != nil {
		return fmt.Errorf("taking account %s out of use: %w", conv.AccountRef, err)
	}

	return nil
}

// countFailure records a failure that counts toward the breaker: the Task is
// retried after a back-off, and fails for good at the BreakerFailures-th.
func (s *Service) countFailure(ctx context.Context, q *store.Queries, now int64, taskID string,
	class FailureClass,
) error {
	n, err := q.RecordTaskFailure(ctx, store.RecordTaskFailureParams{Now: now, ID: taskID})
	if err != nil {
		return fmt.Errorf("counting a failure of %s: %w", taskID, err)
	}

	if n >= BreakerFailures {
		return failTask(ctx, q, now, taskID, fmt.Sprintf("%d failed attempts; the last: %s", n, class))
	}

	notBefore := now + backoff(int(n), s.random()).Milliseconds()

	if err := q.SetTaskNotBefore(ctx, store.SetTaskNotBeforeParams{
		NotBefore: sql.NullInt64{Int64: notBefore, Valid: true}, Now: now, ID: taskID,
	}); err != nil {
		return fmt.Errorf("delaying task %s: %w", taskID, err)
	}

	return transitionTask(ctx, q, now, taskID, TaskReady, BlockedNone, "")
}

// markUnknown records that a Dispatch's outcome is unknown. Its Task is
// blocked until the Dispatch is reattached, reported or settled; nothing
// starts a replacement meanwhile.
func markUnknown(ctx context.Context, q *store.Queries, now int64, d store.Dispatch,
	to DispatchStatus, cause UnknownCause,
) error {
	n, err := q.MarkUnknown(ctx, store.MarkUnknownParams{
		ToStatus: string(to), UnknownCause: nullString(string(cause)), Now: now, ID: d.ID,
		FromStatuses: dispatchFrom(to),
	})
	if err != nil {
		return fmt.Errorf("moving dispatch %s to %s: %w", d.ID, to, err)
	}

	if n != 1 {
		return fmt.Errorf("%w: dispatch %s is %s, cannot become %s", ErrConflict, d.ID, d.Status, to)
	}

	if err := emitDispatchStatus(ctx, q, now, d, to, map[string]any{"cause": string(cause)}); err != nil {
		return err
	}

	return transitionTask(ctx, q, now, d.TaskID, TaskBlocked, BlockedDispatchUnknown, "")
}

// stopFor asks a running Dispatch to stop for a reason of the control plane's own, which settleStopped ends it with once
// the stop is confirmed. One that runs no more is left as it is.
func stopFor(ctx context.Context, q *store.Queries, now int64, d store.Dispatch, reason, stopReason string) error {
	n, err := q.SetStalledReason(ctx, store.SetStalledReasonParams{
		Now: now, Reason: nullString(reason), StopReason: nullString(stopReason), ID: d.ID, Epoch: d.Epoch,
	})
	if err != nil {
		return fmt.Errorf("recording why %s is stopped: %w", d.ID, err)
	}

	if n != 1 {
		return nil
	}

	return requestStop(ctx, q, now, d)
}

// requestStop asks a starting or running Dispatch to stop.
func requestStop(ctx context.Context, q *store.Queries, now int64, d store.Dispatch) error {
	n, err := q.RequestStop(ctx, store.RequestStopParams{Now: now, ID: d.ID})
	if err != nil {
		return fmt.Errorf("stopping dispatch %s: %w", d.ID, err)
	}

	if n != 1 {
		return fmt.Errorf("%w: dispatch %s changed while stopping", ErrConflict, d.ID)
	}

	return emitDispatchStatus(ctx, q, now, d, DispatchStopping, nil)
}

// Reap applies the timers: queued Dispatches expire, lost leases make the
// outcome unknown, unconfirmed stops become stop_unknown, timed-out unknown
// Dispatches are settled as lost, workers without progress are asked to stop
// (their Dispatches end once the stop is confirmed), cancels on nodes silent too
// long end (silentcancel.go), and stalled or overlong
// Dispatches and unavailable nodes are escalated. It also drops ended
// cooldowns, and with the switch silent_handover on it hands over the work of silent nodes (silenthandover.go). One
// transaction, skipped when ReadDB shows no work due. What is
// only kept for a time is Housekeep's.
func (s *Service) Reap(ctx context.Context) (Reaped, error) {
	out := Reaped{
		Expired: []string{}, Unknown: []string{}, StopUnknown: []string{}, Lost: []string{}, Canceled: []string{},
		Escalations: []Escalation{},
	}

	work, err := s.hasReapWork(ctx, s.clock.Now().UnixMilli())
	if err != nil {
		return Reaped{}, fmt.Errorf("reaping: checking work: %w", err)
	}

	silent, err := s.silentWork(ctx, s.clock.Now().UnixMilli())
	if err != nil {
		return Reaped{}, fmt.Errorf("reaping: checking the silent nodes: %w", err)
	}

	cancels, err := s.dueSilentCancels(ctx, s.read())
	if err != nil {
		return Reaped{}, fmt.Errorf("reaping: checking the cancels on silent nodes: %w", err)
	}

	if !work && !silent.work() && len(cancels) == 0 {
		return out, nil
	}

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		if err := s.reapQueued(ctx, q, now, &out); err != nil {
			return err
		}

		if err := reapLeases(ctx, q, now, &out); err != nil {
			return err
		}

		// Before the hour and the hand-over: a cancel wins over both.
		if err := s.reapSilentCancels(ctx, q, now, &out); err != nil {
			return err
		}

		if err := s.reapZombies(ctx, q, now, &out); err != nil {
			return err
		}

		// After the hours that ran out, which end as they always did.
		if err := s.reapSilent(ctx, q, now, &silent, &out); err != nil {
			return err
		}

		if err := reapEscalations(ctx, q, now, &out); err != nil {
			return err
		}

		if err := remindCoordinatorQuestions(ctx, q, now, &out); err != nil {
			return err
		}

		if err := s.tellOwnerOfQuestions(ctx, q, now); err != nil {
			return err
		}

		for _, e := range out.Escalations {
			if err := emitEscalation(ctx, q, now, e); err != nil {
				return err
			}
		}

		return reapCooldowns(ctx, q, now)
	})
	if err != nil {
		return Reaped{}, fmt.Errorf("reaping: %w", err)
	}

	if silent.told {
		s.silent.holdTold()
	}

	return out, nil
}

// hasReapWork runs a cheap read-only check on ReadDB so empty Reap passes skip
// acquiring a BEGIN IMMEDIATE write transaction.
func (s *Service) hasReapWork(ctx context.Context, now int64) (bool, error) {
	const query = `SELECT
		EXISTS (SELECT 1 FROM dispatches WHERE status = 'queued' AND created_at <= ?1)
		OR EXISTS (SELECT 1 FROM dispatches WHERE status IN ('starting', 'running', 'stopping') AND lease_expires_at <= ?2)
		OR EXISTS (SELECT 1 FROM dispatches WHERE status = 'stopping' AND stop_acked_at <= ?3)
		OR EXISTS (SELECT 1 FROM dispatches WHERE status = 'unknown' AND updated_at <= ?6)
		OR EXISTS (SELECT 1 FROM dispatches
			WHERE status = 'running' AND waiting_since IS NULL AND progress_at <= ?7)
		OR EXISTS (SELECT 1 FROM dispatches WHERE status = 'running' AND waiting_since IS NULL AND role_chain <> ''
			AND progress_at = started_at AND started_at <= ?8)
		OR EXISTS (SELECT 1 FROM dispatches
			WHERE status = 'running' AND stalled_at IS NULL AND waiting_since IS NULL AND progress_at <= ?4)
		OR EXISTS (SELECT 1 FROM dispatches
			WHERE status = 'running' AND overrun_at IS NULL AND started_at + waited_ms + ?5 <= coalesce(waiting_since, ?2))
		OR EXISTS (SELECT 1 FROM questions WHERE status = 'open' AND addressed_to = 'owner' AND remind_at <= ?2)
		OR EXISTS (SELECT 1 FROM questions q WHERE q.status = 'open' AND q.addressed_to = 'coordinator'
			AND q.created_at <= ?9 AND NOT EXISTS (SELECT 1 FROM question_reminders m WHERE m.question_id = q.id))
		OR EXISTS (SELECT 1 FROM question_reminders m JOIN questions q ON q.id = m.question_id
			WHERE q.status = 'open' AND q.addressed_to = 'coordinator' AND m.at <= ?9)
		OR EXISTS (SELECT 1 FROM questions q JOIN runs r ON r.id = q.run_id
			WHERE q.status = 'open' AND q.addressed_to = 'coordinator' AND q.created_at <= ?10 AND r.status = 'open'
			AND NOT EXISTS (SELECT 1 FROM todos t WHERE t.idempotency_key = 'hypomnema:question:' || q.id))
		OR EXISTS (SELECT 1 FROM todos t JOIN questions q ON q.id = substr(t.idempotency_key, 20)
			WHERE t.idempotency_hash = 'question' AND t.state = 'open' AND q.status <> 'open')
		OR EXISTS (SELECT 1 FROM account_cooldowns WHERE until <= ?2)
		OR EXISTS (SELECT 1 FROM account_group_cooldowns WHERE until <= ?2)`

	var work bool
	err := s.readDB.QueryRowContext(ctx, query,
		now-QueueTimeout.Milliseconds(),
		now,
		now-StopTimeout.Milliseconds(),
		now-StallAfter.Milliseconds(),
		MaxDuration.Milliseconds(),
		now-UnknownTimeout.Milliseconds(),
		now-ZombieNoProgressAfter.Milliseconds(),
		now-WorkerErrorFirstProgress.Milliseconds(),
		now-CoordinatorQuestionWait.Milliseconds(),
		now-QuestionInboxAfter.Milliseconds(),
	).Scan(&work)

	return work, err
}

func (s *Service) reapQueued(ctx context.Context, q *store.Queries, now int64, out *Reaped) error {
	ids, err := q.ListQueuedSince(ctx, now-QueueTimeout.Milliseconds())
	if err != nil {
		return fmt.Errorf("listing queued dispatches: %w", err)
	}

	flagged := map[string]bool{}

	for _, id := range ids {
		d, err := q.GetDispatch(ctx, id)
		if err != nil {
			return notFound(err, "dispatch", id)
		}

		if err := s.settle(ctx, q, now, d, DispatchExpired, FailureNone, nil, nil, true); err != nil {
			return err
		}

		out.Expired = append(out.Expired, id)

		if flagged[d.NodeID] {
			continue
		}

		recent, err := q.CountRecentNodeExpiries(ctx, store.CountRecentNodeExpiriesParams{
			NodeID: d.NodeID, Since: now - NodeExpiryWindow.Milliseconds(),
		})
		if err != nil {
			return fmt.Errorf("counting recent expiries of node %s: %w", d.NodeID, err)
		}

		if recent >= ExpiriesBeforeUnavailable {
			flagged[d.NodeID] = true

			if _, err := q.MarkNodeUnavailable(ctx, store.MarkNodeUnavailableParams{
				Now: now, Reason: nullString(string(UnavailableExpired)), ID: d.NodeID,
			}); err != nil {
				return fmt.Errorf("marking node %s unavailable: %w", d.NodeID, err)
			}

			out.Escalations = append(out.Escalations, Escalation{
				Kind: EscalationNodeUnavailable, NodeID: d.NodeID, Reason: string(UnavailableExpired),
			})
		}
	}

	return nil
}

func reapLeases(ctx context.Context, q *store.Queries, now int64, out *Reaped) error {
	expired, err := q.ListLeaseExpired(ctx, now)
	if err != nil {
		return fmt.Errorf("listing lost leases: %w", err)
	}

	for _, row := range expired {
		d, err := q.GetDispatch(ctx, row.ID)
		if err != nil {
			return notFound(err, "dispatch", row.ID)
		}

		if DispatchStatus(row.Status) == DispatchStopping {
			if err := markUnknown(ctx, q, now, d, DispatchStopUnknown, UnknownLeaseLost); err != nil {
				return err
			}

			out.StopUnknown = append(out.StopUnknown, row.ID)

			continue
		}

		if err := markUnknown(ctx, q, now, d, DispatchUnknown, UnknownLeaseLost); err != nil {
			return err
		}

		out.Unknown = append(out.Unknown, row.ID)
	}

	stops, err := q.ListStopTimedOut(ctx, now-StopTimeout.Milliseconds())
	if err != nil {
		return fmt.Errorf("listing unconfirmed stops: %w", err)
	}

	for _, id := range stops {
		d, err := q.GetDispatch(ctx, id)
		if err != nil {
			return notFound(err, "dispatch", id)
		}

		if err := markUnknown(ctx, q, now, d, DispatchStopUnknown, UnknownStopTimeout); err != nil {
			return err
		}

		out.StopUnknown = append(out.StopUnknown, id)
	}

	return nil
}

// reapZombies ends the Dispatches unknown for too long, and asks for the stop of the workers without progress: their
// nodes hold them, so a worker that started beside one would share its worktree (issue #2956).
func (s *Service) reapZombies(ctx context.Context, q *store.Queries, now int64, out *Reaped) error {
	unknownIDs, err := q.ListUnknownTimedOut(ctx, now-UnknownTimeout.Milliseconds())
	if err != nil {
		return fmt.Errorf("listing timed-out unknown dispatches: %w", err)
	}

	for _, id := range unknownIDs {
		d, err := q.GetDispatch(ctx, id)
		if err != nil {
			return notFound(err, "dispatch", id)
		}

		summary, err := unknownTimeoutSummary(ctx, q, now, d)
		if err != nil {
			return err
		}

		if err := s.settle(ctx, q, now, d, DispatchFailed, FailureLost,
			&Result{Summary: summary}, nil, false); err != nil {
			return err
		}

		out.Lost = append(out.Lost, id)
	}

	silentIDs, err := q.ListFirstPromptTimedOut(ctx, now-WorkerErrorFirstProgress.Milliseconds())
	if err != nil {
		return fmt.Errorf("listing dispatches silent since they started: %w", err)
	}

	for _, id := range silentIDs {
		d, err := q.GetDispatch(ctx, id)
		if err != nil {
			return notFound(err, "dispatch", id)
		}

		if err := stopFor(ctx, q, now, d, summaryFirstPromptTimeout, stopFirstPrompt); err != nil {
			return err
		}
	}

	zombieIDs, err := q.ListZombieNoProgress(ctx, now-ZombieNoProgressAfter.Milliseconds())
	if err != nil {
		return fmt.Errorf("listing no-progress zombie dispatches: %w", err)
	}

	for _, id := range zombieIDs {
		d, err := q.GetDispatch(ctx, id)
		if err != nil {
			return notFound(err, "dispatch", id)
		}

		if err := stopFor(ctx, q, now, d, summaryZombieNoProgress, stopNoProgress); err != nil {
			return err
		}
	}

	return nil
}

// unknownTimeoutSummary says why an unknown Dispatch ends at UnknownTimeout. A node counts as silent once it was not
// heard from for as long as a lease lasts, so a missed heartbeat of a node in contact is not a silence.
func unknownTimeoutSummary(ctx context.Context, q *store.Queries, now int64, d store.Dispatch) (string, error) {
	if UnknownCause(d.UnknownCause.String) != UnknownLeaseLost {
		return summaryUnknownTimeout, nil
	}

	n, err := q.GetNode(ctx, d.NodeID)
	if err != nil {
		return "", notFound(err, "node", d.NodeID)
	}

	if n.LastSeenAt.Valid && now-n.LastSeenAt.Int64 < LeaseDuration.Milliseconds() {
		return summaryUnknownTimeout, nil
	}

	return summaryNodeSilent, nil
}

// endedByNodeSilence reports whether the control plane ended the Dispatch because its node was silent (issue #2929),
// read from its result. Only the control plane settles a Dispatch as lost, or as canceled with a result, so no worker's
// summary passes for one.
// BranchHasReviewableWork reads the same reason: a push refused for it must not lose its review.
func endedByNodeSilence(d store.Dispatch) (bool, error) {
	canceled := DispatchStatus(d.Status) == DispatchCanceled
	if (FailureClass(d.FailureClass.String) != FailureLost && !canceled) || !d.Result.Valid {
		return false, nil
	}

	var r Result
	if err := json.Unmarshal([]byte(d.Result.String), &r); err != nil {
		return false, fmt.Errorf("decoding the result of %s: %w", d.ID, err)
	}

	if canceled {
		return r.Summary == summarySilentCancel, nil
	}

	return r.Summary == summaryNodeSilent || r.Summary == summarySilentHandover, nil
}

func reapEscalations(ctx context.Context, q *store.Queries, now int64, out *Reaped) error {
	stalled, err := q.MarkStalled(ctx, store.MarkStalledParams{Now: now, ProgressBefore: now - StallAfter.Milliseconds()})
	if err != nil {
		return fmt.Errorf("marking stalled dispatches: %w", err)
	}

	for _, r := range stalled {
		out.Escalations = append(out.Escalations, Escalation{Kind: EscalationStalled, DispatchID: r.ID, NodeID: r.NodeID})
	}

	overrun, err := q.MarkOverrun(ctx, store.MarkOverrunParams{Now: now, MaxMs: MaxDuration.Milliseconds()})
	if err != nil {
		return fmt.Errorf("marking overlong dispatches: %w", err)
	}

	for _, r := range overrun {
		out.Escalations = append(out.Escalations, Escalation{Kind: EscalationOverrun, DispatchID: r.ID, NodeID: r.NodeID})
	}

	due, err := q.ListDueReminders(ctx, now)
	if err != nil {
		return fmt.Errorf("listing due reminders: %w", err)
	}

	for _, r := range due {
		if err := q.SetRemindAt(ctx, store.SetRemindAtParams{
			Now: now, RemindAt: sql.NullInt64{Int64: now + ReminderEvery.Milliseconds(), Valid: true}, ID: r.ID,
		}); err != nil {
			return fmt.Errorf("scheduling the next reminder of %s: %w", r.ID, err)
		}

		out.Escalations = append(out.Escalations, Escalation{
			Kind: EscalationQuestionReminder, DispatchID: r.DispatchID, QuestionID: r.ID,
		})
	}

	return nil
}

func reapCooldowns(ctx context.Context, q *store.Queries, now int64) error {
	if _, err := q.DeleteExpiredCooldowns(ctx, now); err != nil {
		return fmt.Errorf("dropping ended cooldowns: %w", err)
	}
	if _, err := q.DeleteExpiredGroupCooldowns(ctx, now); err != nil {
		return fmt.Errorf("dropping ended group cooldowns: %w", err)
	}

	return nil
}

// GetDispatch returns one Dispatch.
func (s *Service) GetDispatch(ctx context.Context, id string) (Dispatch, error) {
	row, err := s.read().GetDispatch(ctx, id)
	if err != nil {
		return Dispatch{}, notFound(err, "dispatch", id)
	}

	return dispatchFromRow(row)
}

// LatestDispatch returns a Task's most recent Dispatch; ErrNotFound when it
// has none yet.
func (s *Service) LatestDispatch(ctx context.Context, taskID string) (Dispatch, error) {
	row, err := s.read().LastDispatchOfTask(ctx, taskID)
	if err != nil {
		return Dispatch{}, notFound(err, "dispatch of task", taskID)
	}

	return dispatchFromRow(row)
}

// GetConversation returns one Conversation.
func (s *Service) GetConversation(ctx context.Context, id string) (Conversation, error) {
	row, err := s.read().GetConversation(ctx, id)
	if err != nil {
		return Conversation{}, notFound(err, "conversation", id)
	}

	return Conversation{
		ID: row.ID, TaskID: row.TaskID, NodeID: row.NodeID, Worktree: row.Worktree, Runtime: row.Runtime,
		AccountRef: row.AccountRef, CLISessionRef: row.CliSessionRef.String, Status: ConversationStatus(row.Status),
		CloseReason: CloseReason(row.CloseReason.String), CreatedAt: millis(row.CreatedAt),
		UpdatedAt: millis(row.UpdatedAt),
	}, nil
}

// ListEffects returns a Dispatch's outside effects in order.
func (s *Service) ListEffects(ctx context.Context, dispatchID string) ([]Effect, error) {
	rows, err := s.read().ListEffects(ctx, dispatchID)
	if err != nil {
		return nil, fmt.Errorf("listing effects: %w", err)
	}

	out := make([]Effect, 0, len(rows))
	for _, r := range rows {
		out = append(out, Effect{
			Seq: int(r.Seq), Kind: r.Kind, Ref: r.Ref, Phase: EffectPhase(r.Phase), Payload: r.Payload.String,
		})
	}

	return out, nil
}

// nodeCall runs one node call in a transaction, once per request id: a repeat
// with the same payload returns the stored response, another payload is
// refused (Orca's receipts). The Dispatch must belong to the calling node.
func nodeCall[T any](ctx context.Context, s *Service, call NodeCall, method string, payload any,
	fn func(q *store.Queries, now int64, d store.Dispatch) (T, error),
) (T, error) {
	return nodeCallReplay(ctx, s, call, method, payload, fn, nil)
}

// nodeCallReplay is nodeCall whose repeat with its receipt is answered by replay, given the stored response, rather
// than by the stored response alone: for a call whose answer must still be true when it is given again.
func nodeCallReplay[T any](ctx context.Context, s *Service, call NodeCall, method string, payload any,
	fn func(q *store.Queries, now int64, d store.Dispatch) (T, error),
	replay func(q *store.Queries, now int64, d store.Dispatch, stored T) (T, error),
) (T, error) {
	var out T

	if call.NodeID == "" || call.DispatchID == "" || call.RequestID == "" {
		return out, fmt.Errorf("%w: a node call needs the node, the dispatch and a request id", ErrInvalid)
	}

	hash, err := payloadHash(method, call, payload)
	if err != nil {
		return out, err
	}

	s.silent.hear(call.NodeID)

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		r, err := q.GetReceipt(ctx, store.GetReceiptParams{Caller: call.NodeID, RequestID: call.RequestID})
		if err == nil {
			if err := receiptMatches(ctx, q, call, method, payload, hash, r); err != nil {
				return err
			}

			if err := json.Unmarshal([]byte(r.Response), &out); err != nil {
				return fmt.Errorf("decoding the stored response of %s: %w", call.RequestID, err)
			}

			if replay == nil {
				return nil
			}

			d, err := q.GetDispatch(ctx, call.DispatchID)
			if err != nil {
				return notFound(err, "dispatch", call.DispatchID)
			}

			if d.NodeID != call.NodeID {
				return fmt.Errorf("%w: dispatch %s belongs to another node", ErrConflict, d.ID)
			}

			out, err = replay(q, now, d, out)

			return err
		}

		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("reading receipt %s: %w", call.RequestID, err)
		}

		d, err := q.GetDispatch(ctx, call.DispatchID)
		if err != nil {
			return notFound(err, "dispatch", call.DispatchID)
		}

		if d.NodeID != call.NodeID {
			return fmt.Errorf("%w: dispatch %s belongs to another node", ErrConflict, d.ID)
		}

		if err := q.TouchNode(ctx, store.TouchNodeParams{Now: now, ID: call.NodeID}); err != nil {
			return fmt.Errorf("recording that node %s was seen: %w", call.NodeID, err)
		}

		if out, err = fn(q, now, d); err != nil {
			return err
		}

		response, err := json.Marshal(out)
		if err != nil {
			return fmt.Errorf("encoding the response: %w", err)
		}

		if err := q.InsertReceipt(ctx, store.InsertReceiptParams{
			Caller: call.NodeID, RequestID: call.RequestID, Method: method, PayloadHash: hash,
			Response: string(response), Now: now,
		}); err != nil {
			return fmt.Errorf("storing receipt %s: %w", call.RequestID, err)
		}

		return nil
	})

	return out, err
}

// receiptMatches says whether a stored receipt answers this call. For an ask (issue #1553, Q3) the Dispatch must
// still be the node's and live, and a question asked again at a later epoch, as the node moves a queued or unanswered
// one on after a reattach and keeps its report id, gets the question kept at an earlier one. A published pull request
// body the node moves on the same way is answered as kept too (issue #2848). The receipt's payload is
// hashed at each earlier epoch to find it: Temporal answers a repeat by the request id kept with the entity
// (recordactivitytaskstarted/api.go:152-172), and Kafka's producer keeps an attempt's identity across retries
// (RecordAccumulator.java:1036-1048).
func receiptMatches(ctx context.Context, q *store.Queries, call NodeCall, method string, payload any, hash string,
	r store.Receipt,
) error {
	conflict := fmt.Errorf("%w: request %s was already used for another call", ErrConflict, call.RequestID)

	if r.Method != method {
		return conflict
	}

	if method != "ask" {
		if r.PayloadHash == hash {
			return nil
		}

		if method != methodPublishedPRBody {
			return conflict
		}
	}

	d, err := q.GetDispatch(ctx, call.DispatchID)
	if err != nil {
		return notFound(err, "dispatch", call.DispatchID)
	}

	if d.NodeID != call.NodeID {
		return fmt.Errorf("%w: dispatch %s belongs to another node", ErrConflict, d.ID)
	}

	if DispatchStatus(d.Status).settled() {
		return fmt.Errorf("%w: dispatch %s is %s", ErrConflict, d.ID, d.Status)
	}

	if r.PayloadHash == hash {
		return nil
	}

	// Only a call at the Dispatch's own epoch finds what was kept at an earlier one.
	if int64(call.Epoch) != d.Epoch {
		return conflict
	}

	for epoch := range call.Epoch {
		earlier := call
		earlier.Epoch = epoch

		h, err := payloadHash(method, earlier, payload)
		if err != nil {
			return err
		}

		if h == r.PayloadHash {
			return nil
		}
	}

	return conflict
}

// nodeVoid is nodeCall for a call that returns nothing.
func nodeVoid(ctx context.Context, s *Service, call NodeCall, method string, payload any,
	fn func(q *store.Queries, now int64, d store.Dispatch) error,
) error {
	_, err := nodeCall(ctx, s, call, method, payload,
		func(q *store.Queries, now int64, d store.Dispatch) (struct{}, error) {
			return struct{}{}, fn(q, now, d)
		})

	return err
}

func payloadHash(method string, call NodeCall, payload any) (string, error) {
	b, err := json.Marshal(struct {
		Method     string `json:"method"`
		DispatchID string `json:"dispatch_id"`
		Epoch      int    `json:"epoch"`
		Payload    any    `json:"payload"`
	}{method, call.DispatchID, call.Epoch, payload})
	if err != nil {
		return "", fmt.Errorf("encoding the payload: %w", err)
	}

	sum := sha256.Sum256(b)

	return hex.EncodeToString(sum[:]), nil
}

// recordUsed records on the Dispatch what its worker used, as its node reported with its end (issue #2287). A
// node that reported none, an older one or one that could read nothing, leaves what is recorded as it is.
func recordUsed(ctx context.Context, q *store.Queries, id string, r *WorkerUsage) error {
	if r == nil {
		return nil
	}

	if err := q.RecordDispatchResources(ctx, store.RecordDispatchResourcesParams{
		MemoryPeakBytes: nullInt(r.MemoryPeakBytes), CpuUsec: nullInt(r.CPUUsec),
		CpuUserUsec: nullInt(r.CPUUserUsec), CpuSystemUsec: nullInt(r.CPUSystemUsec), ID: id,
	}); err != nil {
		return fmt.Errorf("recording what the worker of %s used: %w", id, err)
	}

	return nil
}

// checkEpoch refuses a call from an epoch other than the Dispatch's current one.
func checkEpoch(d store.Dispatch, call NodeCall) error {
	if int64(call.Epoch) != d.Epoch {
		return fmt.Errorf("%w: epoch %d of dispatch %s is stale; the current one is %d",
			ErrConflict, call.Epoch, d.ID, d.Epoch)
	}

	return nil
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}

	return 0
}

func dispatchFromRow(d store.Dispatch) (Dispatch, error) {
	out := Dispatch{
		ID: d.ID, TaskID: d.TaskID, ConversationID: d.ConversationID, NodeID: d.NodeID,
		Status: DispatchStatus(d.Status), Epoch: int(d.Epoch), FailureClass: FailureClass(d.FailureClass.String),
		UnknownCause: UnknownCause(d.UnknownCause.String), Recovery: d.Recovery == 1,
		ResetsAt: optionalTime(d.ResetsAt), CreatedAt: millis(d.CreatedAt), UpdatedAt: millis(d.UpdatedAt),
		StartedAt: optionalTime(d.StartedAt), LeaseExpiresAt: optionalTime(d.LeaseExpiresAt),
		ProgressAt: optionalTime(d.ProgressAt), StopRequestedAt: optionalTime(d.StopRequestedAt),
		StalledAt: optionalTime(d.StalledAt), OverrunAt: optionalTime(d.OverrunAt),
		SettledAt: optionalTime(d.SettledAt), WaitingSince: optionalTime(d.WaitingSince),
		Waited: time.Duration(d.WaitedMs) * time.Millisecond, GateQuestionID: d.GateQuestionID.String,
		FollowUpID: d.FollowUpID.String,
		Model:      d.Model.String, Effort: d.Effort.String, ProfileVersionID: d.ProfileVersionID.String,
		FallbackFor: d.FallbackFor.String, FallbackUntil: optionalTime(d.FallbackUntil), Handoff: d.Handoff == 1,
		LeftModel: d.LeftModel, LeftReason: d.LeftReason,
		Activity: d.Activity.String, StalledReason: d.StalledReason.String,
		WorkerLost:          d.WorkerLostAt.Valid,
		WorkerLostProcesses: int(d.WorkerLostProcesses.Int64),
		Used: WorkerUsage{
			MemoryPeakBytes: optionalInt(d.MemoryPeakBytes), CPUUsec: optionalInt(d.CpuUsec),
			CPUUserUsec: optionalInt(d.CpuUserUsec), CPUSystemUsec: optionalInt(d.CpuSystemUsec),
		},
	}

	if d.Result.Valid {
		var r Result
		if err := json.Unmarshal([]byte(d.Result.String), &r); err != nil {
			return Dispatch{}, fmt.Errorf("decoding the result of %s: %w", d.ID, err)
		}

		out.Result = &r
	}
	if d.ChainEntry.Valid {
		chain, err := dispatchRoleChain(d)
		if err != nil {
			return Dispatch{}, err
		}
		entry := int(d.ChainEntry.Int64)
		out.ChainEntry = &entry
		out.Runtime = chain[entry-1].Runtime
	}

	return out, nil
}
