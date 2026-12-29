-- name: InsertConversation :exec
INSERT INTO conversations (id, task_id, node_id, worktree, runtime, account_ref, status, created_at, updated_at)
VALUES (@id, @task_id, @node_id, @worktree, @runtime, @account_ref, 'open', @now, @now);

-- name: GetConversation :one
SELECT * FROM conversations WHERE id = @id;

-- name: LatestConversationOfTask :one
SELECT * FROM conversations WHERE task_id = @task_id ORDER BY created_at DESC, rowid DESC LIMIT 1;

-- name: TaskHasStartedDispatch :one
-- Whether any Dispatch of the Task began: a Task with earlier work is not fresh even when its latest Conversation
-- never started (issue #2891).
SELECT EXISTS (SELECT 1 FROM dispatches WHERE task_id = @task_id AND started_at IS NOT NULL);

-- name: ListChatWorktrees :many
-- The worktree of each Task of a chat's Runs that has had one: its newest Conversation's, with its node's name.
SELECT t.id AS task_id, t.run_id, t.profile, t.spec, t.status, c.node_id, c.worktree, n.name AS node_name
FROM runs r
JOIN tasks t ON t.run_id = r.id
JOIN conversations c ON c.id = (
    SELECT c2.id FROM conversations c2 WHERE c2.task_id = t.id ORDER BY c2.created_at DESC, c2.rowid DESC LIMIT 1)
JOIN nodes n ON n.id = c.node_id
WHERE r.chat_id = @chat_id
ORDER BY r.created_at, r.id, t.position;

-- name: CloseConversation :execrows
UPDATE conversations SET status = 'closed', close_reason = @close_reason, updated_at = @now
WHERE id = @id AND status = 'open';

-- name: SetCLISessionRef :exec
UPDATE conversations SET cli_session_ref = @cli_session_ref, updated_at = @now WHERE id = @id;

-- name: InsertDispatch :exec
INSERT INTO dispatches (id, task_id, conversation_id, node_id, status, recovery, gate_question_id, follow_up_id,
                        model, effort, profile_version_id, fallback_for, fallback_until, handoff, cpu_millis,
                        memory_bytes, memory_max_bytes, created_at, updated_at, role_chain, chain_entry,
                        left_model, left_reason)
VALUES (@id, @task_id, @conversation_id, @node_id, 'queued', @recovery, @gate_question_id, @follow_up_id,
        @model, @effort, @profile_version_id, @fallback_for, @fallback_until, @handoff, @cpu_millis, @memory_bytes,
        @memory_max_bytes, @now, @now, @role_chain, @chain_entry, @left_model, @left_reason);

-- name: PreviousDispatchOfTask :one
-- The Dispatch of a Task before this one: the worker a hand-off takes over from.
SELECT p.* FROM dispatches p JOIN dispatches d ON d.task_id = p.task_id
WHERE d.id = @id AND p.declined_low_disk = 0 AND (p.created_at < d.created_at OR (p.created_at = d.created_at AND p.rowid < d.rowid))
ORDER BY p.created_at DESC, p.rowid DESC LIMIT 1;

-- name: EarlierDispatchesOfTask :many
-- The Dispatches of a Task before this one, newest first, with each Dispatch's non-reasoning item count: the workers
-- a hand-off reads (issue #689).
SELECT p.id,
    CAST((SELECT count(*) FROM dispatch_items i WHERE i.dispatch_id = p.id AND i.kind <> 'reasoning') AS INTEGER) AS items
FROM dispatches p JOIN dispatches d ON d.task_id = p.task_id
WHERE d.id = @id AND p.declined_low_disk = 0 AND (p.created_at < d.created_at OR (p.created_at = d.created_at AND p.rowid < d.rowid))
ORDER BY p.created_at DESC, p.rowid DESC;

-- name: TranscriptsOfTask :many
-- The Dispatches of a Task, oldest first, with how many items of their transcripts a worker reads (task_transcript,
-- issue #689): a worker's reasoning is not one.
SELECT d.id, d.status, d.model, d.handoff, d.created_at,
    CAST((SELECT count(*) FROM dispatch_items i WHERE i.dispatch_id = d.id AND i.kind <> 'reasoning') AS INTEGER) AS items
FROM dispatches d WHERE d.task_id = @task_id AND d.declined_low_disk = 0
ORDER BY d.created_at, d.rowid;

-- name: CountFallbacksOfRun :one
-- The Dispatches of a Run that ran under a backup of a profile in one stretch of its limit.
SELECT count(*) FROM dispatches d JOIN tasks t ON t.id = d.task_id
WHERE t.run_id = @run_id AND d.fallback_for = @fallback_for AND d.fallback_until = @fallback_until AND d.declined_low_disk = 0;

-- name: GetDispatch :one
SELECT * FROM dispatches WHERE id = @id;

-- name: LastDispatchOfTask :one
SELECT * FROM dispatches WHERE task_id = @task_id ORDER BY created_at DESC, rowid DESC LIMIT 1;

-- name: ReviewResultAt :one
-- The result a review Task gave a verdict with at @at, which its later follow-ups do not change (issue #2976).
SELECT result FROM dispatches
WHERE task_id = @task_id AND status = 'succeeded' AND settled_at = @at
ORDER BY rowid DESC LIMIT 1;

-- name: ListLastDispatchesOfTasks :many
SELECT d.* FROM tasks t
JOIN dispatches d ON d.id = (
    SELECT l.id FROM dispatches l WHERE l.task_id = t.id
    ORDER BY l.created_at DESC, l.rowid DESC LIMIT 1
)
WHERE t.id IN (sqlc.slice('task_ids'));

-- name: StartWaiting :exec
UPDATE dispatches SET updated_at = @now, waiting_since = coalesce(waiting_since, @now) WHERE id = @id;

-- name: StopWaiting :exec
-- The wait is over: its time leaves the duration limit and the stall timer starts again.
UPDATE dispatches
SET updated_at = @now, waited_ms = waited_ms + (@now - waiting_since), waiting_since = NULL, progress_at = @now,
    stalled_at = NULL
WHERE id = @id AND waiting_since IS NOT NULL;

-- name: ActiveDispatchOfTask :one
SELECT * FROM dispatches
WHERE task_id = @task_id AND status IN ('queued', 'starting', 'running', 'stopping', 'unknown', 'stop_unknown');

-- name: WorktreeDispatches :many
SELECT d.id, d.status, d.accepted_at, d.settled_at, d.declined_low_disk, t.id AS task_id, t.status AS task_status,
       r.id AS run_id, r.status AS run_status, r.finished_at AS run_finished_at, r.repo
FROM conversations c JOIN dispatches d ON d.conversation_id = c.id
JOIN tasks t ON c.task_id = t.id JOIN runs r ON t.run_id = r.id
WHERE c.node_id = @node_id AND c.worktree = @worktree;

-- name: WorktreeDispatchesByPath :many
SELECT d.id, d.status, d.accepted_at, d.settled_at, d.declined_low_disk, t.id AS task_id, t.status AS task_status,
       r.id AS run_id, r.status AS run_status, r.finished_at AS run_finished_at, r.repo,
       n.status AS node_status, n.worktree_root AS node_worktree_root
FROM conversations c
JOIN nodes n ON n.id = c.node_id
JOIN dispatches d ON d.conversation_id = c.id
JOIN tasks t ON c.task_id = t.id
JOIN runs r ON t.run_id = r.id
WHERE c.worktree = @worktree;

-- name: ConversationHadAnotherAccept :one
SELECT EXISTS (SELECT 1 FROM dispatches
WHERE conversation_id = @conversation_id AND id != @id AND accepted_at IS NOT NULL AND declined_low_disk = 0);

-- name: ProtectedWorktrees :many
SELECT DISTINCT c.worktree
FROM conversations c
JOIN nodes n ON n.id = c.node_id
JOIN tasks t ON t.id = c.task_id
JOIN runs r ON r.id = t.run_id
WHERE (c.node_id = @node_id OR (n.status = 'deleted' AND n.worktree_root = @worktree_root))
  AND (r.status = 'open' OR EXISTS (
    SELECT 1 FROM dispatches d WHERE d.conversation_id = c.id AND d.settled_at IS NULL));

-- name: AcceptDispatch :execrows
UPDATE dispatches
SET updated_at = @now, status = 'starting', epoch = epoch + 1, accepted_at = @now,
    lease_expires_at = CAST(@lease_expires_at AS INTEGER)
WHERE dispatches.id = @id AND dispatches.status = 'queued' AND dispatches.node_id = @node_id
  AND dispatches.created_at > @queued_after
  AND EXISTS (SELECT 1 FROM tasks t JOIN nodes n ON n.id = dispatches.node_id WHERE t.id = dispatches.task_id
    AND (n.task_branches <> 0 OR (t.push_branch IS NULL AND t.start_from IS NULL AND t.pr_base IS NULL AND t.push_repo IS NULL)));

-- name: RenewLease :execrows
-- A lease that has run out is never renewed. The first heartbeat after a stop request acknowledges it. A stop that was
-- not confirmed stays the node's (issue #1548): its lease, which the node's hello gave back, is renewed the same way.
UPDATE dispatches
SET updated_at       = @now,
    lease_expires_at = CAST(@lease_expires_at AS INTEGER),
    stop_acked_at    = CASE WHEN status = 'stopping' THEN coalesce(stop_acked_at, @now) ELSE stop_acked_at END
WHERE id = @id AND epoch = @epoch AND status IN ('starting', 'running', 'stopping', 'stop_unknown')
  AND lease_expires_at > @now;

-- name: MarkWorkerLost :execrows
-- The node says its worker's shim is gone while live processes remain in its verified scope and its stop is not proven
-- (issue #2576). The first sighting's time is kept, the count is the last heartbeat's, and nothing ends.
UPDATE dispatches
SET updated_at            = @now,
    worker_lost_at        = coalesce(worker_lost_at, @now),
    worker_lost_processes = @processes
WHERE id = @id AND epoch = @epoch AND status IN ('starting', 'running', 'stopping', 'stop_unknown');

-- name: LatchWorkerLostAlert :execrows
-- Saying the owner once per Dispatch (issue #2576): the first heartbeat after the loss tells him, and later ones,
-- or a control plane that restarts, find the latch set.
UPDATE dispatches SET worker_lost_alerted_at = CAST(@now AS INTEGER)
WHERE id = @id AND epoch = @epoch AND worker_lost_at IS NOT NULL AND worker_lost_alerted_at IS NULL;

-- name: ClearWorkerLost :execrows
-- The worker's stop is proven, or the node no longer reports it lost: the board's state ends, and the alert latch stays
-- so the same Dispatch never tells the owner twice (issue #2576).
UPDATE dispatches SET updated_at = @now, worker_lost_at = NULL, worker_lost_processes = NULL
WHERE id = @id AND epoch = @epoch AND worker_lost_at IS NOT NULL;

-- name: RetainLease :execrows
-- A node's hello renews the lease of a Dispatch it is told to retain, even one that ran out while the control plane
-- was down and before the reaper marked it unknown (issue #833), and of a stop that was not confirmed (issue #1548).
UPDATE dispatches
SET updated_at = @now, lease_expires_at = CAST(@lease_expires_at AS INTEGER)
WHERE id = @id AND epoch = @epoch AND status IN ('starting', 'running', 'stopping', 'stop_unknown');

-- name: MarkStarted :execrows
UPDATE dispatches
SET updated_at = @now, status = 'running', started_at = @now, progress_at = @now, process_ref = @process_ref
WHERE id = @id AND epoch = @epoch AND status = 'starting';

-- name: MarkProgress :execrows
UPDATE dispatches SET updated_at = @now, progress_at = @now, stalled_at = NULL
WHERE id = @id AND epoch = @epoch AND status = 'running';

-- name: SetStalledReason :execrows
-- The control plane stops a worker that loops (issue #359) or makes no progress (issue #2956): the reason is kept so
-- that the stop it asks for ends the Dispatch failed, and stop_reason says how, NULL for a loop.
UPDATE dispatches SET updated_at = @now, stalled_reason = @reason, stop_reason = @stop_reason
WHERE id = @id AND epoch = @epoch AND status = 'running';

-- name: RecentAttemptEvidence :many
-- The Task's last settled Dispatches, newest first, with how many tool results each had and how many succeeded
-- (issue #359). A tool result's item has "failed": true only when it failed.
SELECT d.id, d.status,
       CAST((SELECT count(*) FROM dispatch_items i WHERE i.dispatch_id = d.id AND i.kind = 'tool_result') AS INTEGER)
           AS results,
       CAST((SELECT count(*) FROM dispatch_items i
             WHERE i.dispatch_id = d.id AND i.kind = 'tool_result'
               AND coalesce(json_extract(i.data, '$.failed'), 0) = 0) AS INTEGER) AS ok
FROM dispatches d
WHERE d.task_id = @task_id AND d.settled_at IS NOT NULL
ORDER BY d.settled_at DESC, d.rowid DESC
LIMIT @lim;

-- name: RequestStop :execrows
UPDATE dispatches SET updated_at = @now, status = 'stopping', stop_requested_at = @now
WHERE id = @id AND status IN ('starting', 'running');

-- name: SetCancelStopReason :exec
-- The cause of a cancel asked while the Dispatch may still run, read when it settles (issue #2782). updated_at is left
-- alone: an unknown Dispatch's recovery deadline counts from it (ListUnknownTimedOut).
UPDATE dispatches SET stop_reason = @stop_reason WHERE id = @id;

-- name: RequestSteeredStop :execrows
UPDATE dispatches SET updated_at = @now, status = 'stopping', stop_requested_at = @now, stop_reason = @stop_reason, progress_at = @now, stalled_at = NULL
WHERE id = @id AND status IN ('starting', 'running');

-- name: MarkDispatchResumeFailed :exec
UPDATE dispatches SET updated_at = @now, resume_failed = 1 WHERE id = @id;

-- name: MarkUnknown :execrows
-- A Dispatch whose outcome became unknown is no longer one the node reports lost (issue #2576); a stop_unknown one
-- still is, and its node's heartbeats keep the state.
UPDATE dispatches
SET status = @to_status, unknown_cause = @unknown_cause, lease_expires_at = NULL, updated_at = @now,
    worker_lost_at = CASE WHEN @to_status = 'stop_unknown' THEN worker_lost_at END,
    worker_lost_processes = CASE WHEN @to_status = 'stop_unknown' THEN worker_lost_processes END
WHERE id = @id AND status IN (sqlc.slice('from_statuses'));

-- name: SettleDispatch :execrows
-- A lost worker's state ends with its Dispatch, whether its stop was confirmed or not (issues #2576, #2929).
UPDATE dispatches
SET updated_at = @now, status = @to_status, failure_class = @failure_class, unknown_cause = NULL,
    result = @result, resets_at = @resets_at, lease_expires_at = NULL, settled_at = @now,
    waited_ms = waited_ms + coalesce(@now - waiting_since, 0), waiting_since = NULL,
    worker_lost_at = NULL, worker_lost_processes = NULL
WHERE id = @id AND status IN (sqlc.slice('from_statuses'));

-- name: Reattach :execrows
UPDATE dispatches
SET updated_at = @now, status = 'running', epoch = epoch + 1, unknown_cause = NULL,
    lease_expires_at = CAST(@lease_expires_at AS INTEGER)
WHERE id = @id AND status = 'unknown' AND unknown_cause = 'lease_lost' AND epoch = @epoch
  AND node_id = @node_id AND process_ref = CAST(@process_ref AS TEXT);

-- name: RestoreReattached :execrows
-- A reattach the control plane took, sent again after the Dispatch's lease ran out once more (issue #1546, D1; review
-- round 1 of PR #1708): the Dispatch runs again at the epoch that reattach gave, with a lease, before the node is told.
UPDATE dispatches
SET updated_at = @now, status = 'running', unknown_cause = NULL,
    lease_expires_at = CAST(@lease_expires_at AS INTEGER)
WHERE id = @id AND status = 'unknown' AND unknown_cause = 'lease_lost' AND epoch = @epoch
  AND node_id = @node_id AND process_ref = CAST(@process_ref AS TEXT);

-- name: ListQueuedSince :many
SELECT id FROM dispatches WHERE status = 'queued' AND created_at <= @created_before ORDER BY created_at;

-- name: ListLeaseExpired :many
SELECT id, status FROM dispatches
WHERE status IN ('starting', 'running', 'stopping') AND lease_expires_at <= CAST(@now AS INTEGER)
ORDER BY lease_expires_at;

-- name: ListStopTimedOut :many
SELECT id FROM dispatches WHERE status = 'stopping' AND stop_acked_at <= CAST(@acked_before AS INTEGER) ORDER BY stop_acked_at;

-- name: ListUnknownTimedOut :many
SELECT id FROM dispatches
WHERE status = 'unknown' AND updated_at <= CAST(@updated_before AS INTEGER)
ORDER BY updated_at;

-- name: ListZombieNoProgress :many
-- A lost worker makes no progress while its processes live on, and is not ended for that (issue #2576).
SELECT id FROM dispatches
WHERE status = 'running' AND waiting_since IS NULL AND worker_lost_at IS NULL
  AND progress_at <= CAST(@progress_before AS INTEGER)
ORDER BY progress_at;

-- name: ListFirstPromptTimedOut :many
-- A role-routed Dispatch that has made no progress at all since it started, past the first-prompt timeout (issue #1997).
-- A lost worker is left out, as from ListZombieNoProgress (issue #2576).
SELECT id FROM dispatches
WHERE status = 'running' AND waiting_since IS NULL AND role_chain <> '' AND worker_lost_at IS NULL
  AND progress_at = started_at AND started_at <= CAST(@started_before AS INTEGER)
ORDER BY started_at;

-- name: MarkStalled :many
UPDATE dispatches SET updated_at = @now, stalled_at = @now
WHERE status = 'running' AND stalled_at IS NULL AND waiting_since IS NULL
  AND progress_at <= CAST(@progress_before AS INTEGER)
RETURNING id, node_id;

-- name: MarkOverrun :many
-- Running time leaves out the time spent waiting for answers, including a wait still under way.
UPDATE dispatches SET updated_at = @now, overrun_at = @now
WHERE status = 'running' AND overrun_at IS NULL
  AND started_at + waited_ms + CAST(@max_ms AS INTEGER) <= coalesce(waiting_since, @now)
RETURNING id, node_id;

-- name: NodesToAvoidForTasks :many
-- The nodes each of the Tasks expired on, or failed to start on, since (issue #2261), read once for a pass of the
-- scheduler (issue #1586). @since comes before the slice: sqlc numbers a parameter after a slice by its place in the
-- query, which the slice's own parameters take, so a later @since would be bound to the second Task's id (as
-- ListKeysThatUsedAccounts orders them). The unary + keeps the planner off dispatches_status, which would read every
-- expired Dispatch there ever was, and on each Task's own Dispatches (SQLite's query optimizer overview,
-- "Disqualifying WHERE clause terms using unary-+"). A node may come twice for a Task; the caller makes a set of them.
SELECT task_id, node_id, CAST(status = 'failed' AS INTEGER) AS start_failed FROM dispatches
WHERE settled_at >= CAST(@since AS INTEGER) AND task_id IN (sqlc.slice('task_ids')) AND +status IN ('expired', 'failed')
  AND declined_low_disk = 0 AND (status = 'expired' OR failure_class = 'start_failed');

-- name: CountRecentNodeExpiries :one
SELECT count(*) FROM dispatches
WHERE node_id = @node_id AND status = 'expired' AND declined_low_disk = 0 AND settled_at >= CAST(@since AS INTEGER);

-- name: FailedStartsOnOtherNodes :many
-- The Task's starts that failed on nodes other than @node_id since its last Dispatch that started before @id: the
-- failures the start of @id on @node_id takes back from the Task and proves against their nodes (issue #2261).
SELECT d.id, d.node_id FROM dispatches d
WHERE d.task_id = @task_id AND d.status = 'failed' AND d.failure_class = 'start_failed' AND d.node_id <> @node_id
  AND d.settled_at >= coalesce((SELECT max(s.started_at) FROM dispatches s
                              WHERE s.task_id = @task_id AND s.id <> @id AND s.started_at IS NOT NULL), 0);

-- name: CountProvenStartFailuresInARow :one
-- The Tasks whose start failed on the node since a worker last started there, and that then started on another node
-- (issue #2261): a failure the same Task did not get past elsewhere proves nothing about the node.
SELECT CAST(count(DISTINCT d.task_id) AS INTEGER) FROM dispatches d
WHERE d.node_id = @node_id AND d.status = 'failed' AND d.failure_class = 'start_failed'
  AND d.settled_at > coalesce((SELECT max(s.started_at) FROM dispatches s
                               WHERE s.node_id = @node_id AND s.started_at IS NOT NULL), -1)
  AND EXISTS (SELECT 1 FROM dispatches o
              WHERE o.task_id = d.task_id AND o.node_id <> d.node_id AND o.started_at >= d.settled_at);

-- name: LastFailedStartOfNode :one
SELECT result FROM dispatches
WHERE node_id = @node_id AND status = 'failed' AND failure_class = 'start_failed'
ORDER BY settled_at DESC, rowid DESC LIMIT 1;

-- name: MarkDispatchDeclinedLowDisk :exec
UPDATE dispatches SET declined_low_disk = 1 WHERE id = @id;

-- name: GetReceipt :one
SELECT * FROM receipts WHERE caller = @caller AND request_id = @request_id;

-- name: InsertReceipt :exec
INSERT INTO receipts (caller, request_id, method, payload_hash, response, created_at)
VALUES (@caller, @request_id, @method, @payload_hash, @response, @now);

-- name: HasReceiptsBefore :one
SELECT CAST(EXISTS (SELECT 1 FROM receipts WHERE created_at < @created_before) AS INTEGER) AS found;

-- name: DeleteReceiptsBefore :execrows
DELETE FROM receipts WHERE rowid IN (
    SELECT rowid FROM receipts r WHERE r.created_at < @created_before ORDER BY r.created_at, rowid LIMIT @lim);

-- name: NewestReceiptToTrim :one
-- An ask's receipt is kept until the retention drops it: it links a question asked again after a reattach to the one
-- kept (issue #1553).
SELECT caller, request_id, created_at FROM receipts WHERE method <> 'ask'
ORDER BY created_at DESC, rowid DESC LIMIT 1 OFFSET @keep;

-- name: TrimReceipts :execrows
-- The receipts up to the one NewestReceiptToTrim read, itself included. They stay the ones to drop whatever was written
-- since: a new receipt only adds to those newer than them.
DELETE FROM receipts WHERE rowid IN (
    SELECT rowid FROM receipts r
    WHERE r.method <> 'ask' AND r.created_at <= @created_at AND (r.created_at < @created_at OR rowid <= (
        SELECT rowid FROM receipts n WHERE n.caller = @caller AND n.request_id = @request_id))
    ORDER BY r.created_at, rowid LIMIT @lim);

-- name: HasUnusedMaskVersions :one
SELECT CAST(EXISTS (SELECT 1 FROM vault_mask_versions m WHERE NOT EXISTS (
    SELECT 1 FROM vault_mask_read_contexts r
    WHERE r.version_id = m.id AND (r.settled_at IS NULL OR r.settled_at >= CAST(@settled_before AS INTEGER))
)) AS INTEGER) AS found;

-- name: RecordEffect :execrows
-- An intent is inserted; a done either completes the intent with the same seq or is inserted on its own.
INSERT INTO dispatch_effects (dispatch_id, seq, kind, ref, phase, payload, created_at, updated_at)
VALUES (@dispatch_id, @seq, @kind, @ref, @phase, @payload, @now, @now)
ON CONFLICT (dispatch_id, seq) DO UPDATE
SET phase = 'done', ref = excluded.ref, payload = excluded.payload, updated_at = excluded.updated_at
WHERE dispatch_effects.phase = 'intent' AND excluded.phase = 'done' AND dispatch_effects.kind = excluded.kind;

-- name: ListEffects :many
SELECT * FROM dispatch_effects WHERE dispatch_id = @dispatch_id ORDER BY seq;

-- name: RecordPublishedHead :exec
INSERT INTO dispatch_effects (dispatch_id, seq, kind, ref, phase, payload, created_at, updated_at)
SELECT @dispatch_id, (SELECT coalesce(max(seq), 0) + 1 FROM dispatch_effects WHERE dispatch_id = @dispatch_id),
       'git_push', @branch, 'done', @sha, @now, @now
WHERE NOT EXISTS (SELECT 1 FROM dispatch_effects WHERE dispatch_id = @dispatch_id
                  AND kind = 'git_push' AND ref = @branch AND phase = 'done' AND payload = @sha);

-- name: ListPublishedHeads :many
SELECT DISTINCT e.ref AS branch, CAST(e.payload AS TEXT) AS sha
FROM tasks t JOIN dispatches d ON d.task_id = t.id JOIN dispatch_effects e ON e.dispatch_id = d.id
WHERE t.run_id = @run_id AND e.kind = 'git_push' AND e.phase = 'done' AND e.payload IS NOT NULL
ORDER BY branch, sha;

-- name: RecordPublishedPRBody :exec
-- Only the body published last is not recorded again: A, B, A are three changes.
INSERT INTO dispatch_effects (dispatch_id, seq, kind, ref, phase, payload, created_at, updated_at)
SELECT @dispatch_id, (SELECT coalesce(max(seq), 0) + 1 FROM dispatch_effects WHERE dispatch_id = @dispatch_id),
       'pr_body_update', @pull_request, 'done', @payload, @now, @now
WHERE NOT EXISTS (SELECT 1 FROM dispatch_effects e WHERE e.dispatch_id = @dispatch_id
                  AND e.kind = 'pr_body_update' AND e.ref = @pull_request AND e.phase = 'done' AND e.payload = @payload
                  AND e.seq = (SELECT max(l.seq) FROM dispatch_effects l WHERE l.dispatch_id = @dispatch_id
                               AND l.kind = 'pr_body_update' AND l.ref = @pull_request));

-- name: LatestPublishedPRBodyOfTask :one
SELECT e.ref AS pull_request, CAST(e.payload AS TEXT) AS payload, e.updated_at AS recorded_at
FROM dispatches d
JOIN dispatch_effects e ON e.dispatch_id = d.id
WHERE d.task_id = @task_id AND e.kind = 'pr_body_update' AND e.phase = 'done' AND e.payload IS NOT NULL
  AND e.ref = @pull_request COLLATE NOCASE
ORDER BY e.updated_at DESC, d.created_at DESC, e.seq DESC
LIMIT 1;

-- name: UpsertCooldown :exec
INSERT INTO account_cooldowns (runtime, account_ref, until, code, reason)
VALUES (@runtime, @account_ref, @until, @code, @reason)
ON CONFLICT (runtime, account_ref) DO UPDATE
SET until = max(account_cooldowns.until, excluded.until), code = excluded.code, reason = excluded.reason,
    revision = account_cooldowns.revision + 1;

-- name: UpsertGroupCooldown :exec
INSERT INTO account_group_cooldowns (runtime, account_ref, quota_group, until, code, reason)
VALUES (@runtime, @account_ref, @quota_group, @until, @code, @reason)
ON CONFLICT (runtime, account_ref, quota_group) DO UPDATE
SET until = max(account_group_cooldowns.until, excluded.until), code = excluded.code, reason = excluded.reason,
    revision = account_group_cooldowns.revision + 1;

-- name: GetGroupCooldown :one
SELECT * FROM account_group_cooldowns
WHERE runtime = @runtime AND account_ref = @account_ref AND quota_group = @quota_group AND until > @now;

-- name: DeleteGroupCooldownIfUnchanged :execrows
DELETE FROM account_group_cooldowns
WHERE runtime = @runtime AND account_ref = @account_ref AND quota_group = @quota_group
  AND until = @until AND code = @code AND reason = @reason AND revision = @revision;

-- name: DeleteGroupCooldownsByCode :exec
DELETE FROM account_group_cooldowns
WHERE runtime = @runtime AND account_ref = @account_ref AND code = @code;

-- name: DeleteExpiredGroupCooldowns :execrows
DELETE FROM account_group_cooldowns WHERE until <= @now;

-- name: ReplaceUsageCooldown :execrows
-- Replaces an active usage_limit cooldown with a named window reset (issue #1835).
-- Cooldowns of other kinds (rate_limit, auth, billing, overloaded, unknown) stay untouched.
UPDATE account_cooldowns
SET until = @until, reason = @reason, revision = revision + 1
WHERE runtime = @runtime AND account_ref = @account_ref AND code = 'usage_limit' AND until > @now;

-- name: GetCooldown :one
SELECT * FROM account_cooldowns WHERE runtime = @runtime AND account_ref = @account_ref AND until > @now;

-- name: DeleteCooldownIfUnchanged :execrows
-- An account's cooldown ends only when it is still the one read (issue #1438).
DELETE FROM account_cooldowns
WHERE runtime = @runtime AND account_ref = @account_ref AND until = @until AND code = @code AND reason = @reason
  AND revision = @revision;

-- name: DeleteCooldownByCode :exec
-- Turning an account back on clears a rest of that kind (issue #2433).
DELETE FROM account_cooldowns
WHERE runtime = @runtime AND account_ref = @account_ref AND code = @code;

-- name: ListGatewayTasksWaitingUntil :many
-- Ready Tasks whose last Dispatch ran through the gateway and ended on a rate limit that resets at @resets_at: the
-- wait placement holds them by (resolve's gatewayUntil, afterSettle's not_before). INDEXED BY: as in
-- ListGatewayTasksHeld (issue #2972).
SELECT t.id AS task_id, t.not_before, d.id AS dispatch_id, d.model
FROM tasks t INDEXED BY tasks_ready
JOIN dispatches d ON d.id = (SELECT l.id FROM dispatches l WHERE l.task_id = t.id
                             ORDER BY l.created_at DESC, l.rowid DESC LIMIT 1)
JOIN conversations c ON c.id = d.conversation_id
WHERE t.status = 'ready' AND c.account_ref = @account_ref AND d.failure_class = 'rate_limited'
  AND d.resets_at = @resets_at
ORDER BY t.id;

-- name: ListAccountTasksHeld :many
-- Ready Tasks whose last Dispatch ran on @account_ref and ended on a rate limit that still holds them after @now
-- (afterSettle's not_before or dispatch resets_at). INDEXED BY: as in ListGatewayTasksHeld (issue #2972).
SELECT t.id AS task_id, t.not_before, d.id AS dispatch_id, d.resets_at, d.model, c.runtime
FROM tasks t INDEXED BY tasks_ready
JOIN dispatches d ON d.id = (SELECT l.id FROM dispatches l WHERE l.task_id = t.id
                             ORDER BY l.created_at DESC, l.rowid DESC LIMIT 1)
JOIN conversations c ON c.id = d.conversation_id
WHERE t.status = 'ready' AND c.account_ref = @account_ref AND d.failure_class = 'rate_limited'
  AND (d.resets_at > @now OR t.not_before > @now)
ORDER BY t.id;

-- name: ClearDispatchReset :exec
UPDATE dispatches SET resets_at = NULL WHERE id = @id AND resets_at = @resets_at;

-- name: ClearTaskNotBefore :exec
UPDATE tasks SET not_before = NULL, updated_at = @now WHERE id = @id AND not_before = @not_before;

-- name: DeleteExpiredCooldowns :execrows
DELETE FROM account_cooldowns WHERE until <= @now;

-- name: PushedOtherHeadSince :one
-- Whether a node reported pushing branch on (repo_host, repo) to a commit other than sha after since: what a read of
-- its pull request found before then is no longer its head (issues #1801, #2376).
SELECT CAST(count(*) AS INTEGER) AS n
FROM dispatch_effects de
JOIN dispatches d ON d.id = de.dispatch_id
JOIN tasks t ON t.id = d.task_id
JOIN runs r ON r.id = t.run_id
WHERE de.kind = 'git_push' AND de.phase = 'done' AND de.ref = CAST(@branch AS TEXT)
  AND lower(COALESCE(r.repo_host, '')) = lower(CAST(@repo_host AS TEXT))
  AND lower(COALESCE(NULLIF(t.push_repo, ''), r.repo, '')) = lower(CAST(@repo AS TEXT))
  AND de.payload IS NOT NULL AND lower(CAST(de.payload AS TEXT)) <> CAST(@sha AS TEXT) AND de.created_at > @since;

-- name: ListRecentWorkerErrorEntries :many
-- The chain entries of role-routed Dispatches that ended worker_error since a moment, with the role and kind of their
-- Task: the entries the other Tasks skip for a while (issue #1997). The + keeps SQLite off dispatches_status, which
-- reads every Dispatch that ever failed, and on dispatches_settled, which reads the last minute's (issue #2921).
SELECT t.profile, t.kind, d.role_chain, d.chain_entry, CAST(max(d.settled_at) AS INTEGER) AS settled_at
FROM dispatches d JOIN tasks t ON t.id = d.task_id
WHERE +d.status = 'failed' AND d.failure_class = 'worker_error' AND d.role_chain <> '' AND d.chain_entry IS NOT NULL
  AND d.settled_at >= @since
GROUP BY t.profile, t.kind, d.role_chain, d.chain_entry;

-- name: RecordDispatchResources :exec
UPDATE dispatches
SET memory_peak_bytes = @memory_peak_bytes, cpu_usec = @cpu_usec, cpu_user_usec = @cpu_user_usec,
    cpu_system_usec = @cpu_system_usec
WHERE id = @id;

-- name: GetResourceSampleVersion :one
-- Moves with every change to what ListRecentDispatchResourceSamples reads (issue #2921).
SELECT version FROM resource_sample_version WHERE id = 1;

-- name: ListRecentDispatchResourceSamples :many
-- Finished Dispatches within the VPA history window (issue #2287), with their resolved profile, git host,
-- repository, recorded memory peak and CPU time, running duration, requested memory, and whether OOM-killed;
-- with the learned ceiling it ran under and its node's memory and reserve now, for the ceiling an OOM kill hit
-- (issue #2700). A column read here needs a trigger that moves resource_sample_version.
SELECT CAST(COALESCE(NULLIF(v.profile, ''), t.profile) AS TEXT) AS profile,
       CAST(COALESCE(r.repo_host, '') AS TEXT) AS repo_host,
       CAST(COALESCE(NULLIF(t.push_repo, ''), r.repo, '') AS TEXT) AS repo,
       d.started_at,
       d.settled_at,
       d.waited_ms,
       d.memory_bytes,
       d.memory_peak_bytes,
       d.cpu_usec,
       CAST(CASE WHEN json_valid(d.result) AND json_extract(d.result, '$.exit.reason') = 'oom_killed' THEN 1 ELSE 0 END AS INTEGER) AS oom_killed,
       CAST(COALESCE(d.memory_max_bytes, 0) AS INTEGER) AS memory_max_bytes,
       CAST(COALESCE(n.memory_bytes, 0) AS INTEGER) AS node_memory_bytes,
       CAST(COALESCE(n.reserved_memory_bytes, 0) AS INTEGER) AS node_reserved_memory_bytes
FROM dispatches d
JOIN tasks t ON t.id = d.task_id
JOIN runs r ON r.id = t.run_id
LEFT JOIN profile_versions v ON v.id = d.profile_version_id
LEFT JOIN nodes n ON n.id = d.node_id
WHERE d.settled_at IS NOT NULL
  AND d.settled_at >= CAST(@since AS INTEGER)
  AND d.declined_low_disk = 0
  AND (d.memory_peak_bytes IS NOT NULL
       OR d.cpu_usec IS NOT NULL
       OR (json_valid(d.result) AND json_extract(d.result, '$.exit.reason') = 'oom_killed'))
ORDER BY d.settled_at ASC, d.rowid ASC;

-- name: ListGatewayTasksHeld :many
-- Ready Tasks whose last Dispatch ran through the gateway and ended on a rate limit settled before @before that still
-- holds them after @now (resolve's gatewayUntil, afterSettle's not_before). INDEXED BY: without statistics SQLite
-- walks every Task in id order instead (issue #2972).
SELECT t.id AS task_id, d.model
FROM tasks t INDEXED BY tasks_ready
JOIN dispatches d ON d.id = (SELECT l.id FROM dispatches l WHERE l.task_id = t.id
                             ORDER BY l.created_at DESC, l.rowid DESC LIMIT 1)
JOIN conversations c ON c.id = d.conversation_id
WHERE t.status = 'ready' AND c.account_ref = @account_ref AND d.failure_class = 'rate_limited'
  AND d.settled_at < @before AND (d.resets_at > @now OR t.not_before > @now)
ORDER BY t.id;
