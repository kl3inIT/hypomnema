-- name: InsertNode :exec
INSERT INTO nodes (id, name, status, max_dispatches, created_at, updated_at)
VALUES (@id, @name, 'active', @max_dispatches, @now, @now);

-- name: GetNode :one
SELECT * FROM nodes WHERE id = @id;

-- name: ListNodes :many
-- Every node that has not been removed.
SELECT * FROM nodes WHERE status <> 'deleted' ORDER BY name;

-- name: NodeHello :execrows
-- A machine waited for, or given up on, that says hello is ready; one that was started is on.
UPDATE nodes
SET updated_at = @now, last_seen_at = @now, worktree_root = @worktree_root, runtimes = @runtimes,
    daemon_version = @daemon_version, os = @os, arch = @arch, cpus = @cpus, memory_bytes = @memory_bytes,
    disk_bytes = @disk_bytes, unavailable_at = NULL, unavailable_reason = NULL, terminal = @terminal,
    device = @device, kvm = @kvm, task_branches = @task_branches,
    temp_isolation = sqlc.narg(temp_isolation), temp_isolation_reason = @temp_isolation_reason,
    memory_limit = sqlc.narg(memory_limit), memory_limit_reason = @memory_limit_reason,
    disk_policy = max(disk_policy, @disk_policy), disk_free_bytes = NULL, disk_sample_at = NULL,
    machine_error = CASE WHEN machine_state IN ('provisioning', 'provision_failed') THEN NULL ELSE machine_error END,
    machine_state = CASE WHEN machine_state IN ('provisioning', 'provision_failed') THEN 'ready' ELSE machine_state END,
    machine_power = CASE WHEN machine_power = 'starting' THEN NULL ELSE machine_power END
WHERE id = @id AND status <> 'deleted';

-- name: GetNodeBootID :one
SELECT boot_id FROM nodes WHERE id = @id;

-- name: SetNodeBootID :exec
UPDATE nodes SET boot_id = @boot_id WHERE id = @id;

-- name: TouchNode :exec
UPDATE nodes SET last_seen_at = CAST(@now AS INTEGER) WHERE id = @id;

-- name: SetNodeDisk :execrows
UPDATE nodes SET disk_policy = 1, disk_free_bytes = @disk_free_bytes, disk_floor_bytes = @disk_floor_bytes,
    disk_trim_bytes = @disk_trim_bytes, disk_sample_at = @disk_sample_at
WHERE id = @id AND status <> 'deleted';

-- name: SetNodeDiskAlert :exec
UPDATE nodes SET disk_alert = @disk_alert, disk_alert_until = @disk_alert_until WHERE id = @id;

-- name: SetNodeGitHosts :execrows
UPDATE nodes SET git_hosts = @git_hosts WHERE id = @id AND status <> 'deleted';

-- name: SetNodeRuntimes :execrows
-- The agent CLIs a node has now, said in a heartbeat once one was installed (issue #107).
UPDATE nodes SET runtimes = @runtimes WHERE id = @id AND status <> 'deleted';

-- name: SetNodeTools :execrows
UPDATE nodes SET tools = @tools WHERE id = @id AND status <> 'deleted';

-- name: SetNodeStats :execrows
UPDATE nodes
SET cpu_percent = @cpu_percent, memory_used_bytes = @memory_used_bytes, disk_used_bytes = @disk_used_bytes,
    load1 = @load1, gpus = @gpus, stats_at = @now, workers_cpu_percent = @workers_cpu_percent,
    workers_memory_bytes = @workers_memory_bytes, recent_stats = @recent_stats
WHERE id = @id AND status <> 'deleted';

-- name: SetNodeMaxDispatches :execrows
-- A node's optional cap, NULL for none, which the owner changes after the node was added (issues #660, #731).
UPDATE nodes SET updated_at = @now, max_dispatches = @max_dispatches WHERE id = @id AND status <> 'deleted';

-- name: SetNodeNamedOnly :execrows
-- Whether a node takes only work that names it (issue #2297).
UPDATE nodes SET updated_at = @now, named_only = @named_only WHERE id = @id AND status <> 'deleted';

-- name: FindLiveNode :many
-- The nodes not removed whose id or name is ref (issue #2297): a Task names its node by either.
SELECT id FROM nodes WHERE status <> 'deleted' AND (id = @ref OR name = @ref) ORDER BY id;

-- name: SetNodeReserved :execrows
-- What the owner keeps back from a node's capacity (issue #731).
UPDATE nodes SET updated_at = @now, reserved_cpu_millis = @reserved_cpu_millis,
    reserved_memory_bytes = @reserved_memory_bytes
WHERE id = @id AND status <> 'deleted';

-- name: SetNodeStatus :execrows
UPDATE nodes SET updated_at = @now, status = @status WHERE id = @id AND status <> 'deleted';

-- name: ResumeNode :execrows
UPDATE nodes SET updated_at = @now, status = 'active', unavailable_at = NULL, unavailable_reason = NULL
WHERE id = @id AND status <> 'deleted';

-- name: DeleteNode :execrows
UPDATE nodes SET updated_at = @now, status = 'deleted', deleted_at = @now WHERE id = @id AND status <> 'deleted';

-- name: MarkNodeUnavailable :execrows
UPDATE nodes SET updated_at = @now, unavailable_at = @now, unavailable_reason = @reason
WHERE id = @id AND unavailable_at IS NULL;

-- name: ClearNodeStartFailedMark :execrows
-- A worker started on the node: a mark for failed starts no longer holds (issue #2261).
UPDATE nodes SET updated_at = @now, unavailable_at = NULL, unavailable_reason = NULL
WHERE id = @id AND unavailable_reason = 'start_failed';

-- name: InsertNodeToken :exec
INSERT INTO node_tokens (id, node_id, name, token_hash, created_at) VALUES (@id, @node_id, @name, @token_hash, @now);

-- name: GetLiveNodeTokenByHash :one
-- The token, when it is not revoked and its node has not been removed nor is being removed (issue #996).
SELECT t.* FROM node_tokens t JOIN nodes n ON n.id = t.node_id
WHERE t.token_hash = @token_hash AND t.revoked_at IS NULL AND n.status <> 'deleted'
  AND coalesce(n.machine_state, '') NOT IN ('deleting', 'delete_failed');

-- name: GetNodeToken :one
SELECT * FROM node_tokens WHERE id = @id;

-- name: ListNodeTokens :many
SELECT * FROM node_tokens WHERE node_id = @node_id ORDER BY created_at, id;

-- name: RevokeNodeToken :execrows
UPDATE node_tokens SET revoked_at = @now, revoke_reason = @reason WHERE id = @id AND revoked_at IS NULL;

-- name: RevokeNodeTokens :exec
UPDATE node_tokens SET revoked_at = @now, revoke_reason = @reason WHERE node_id = @node_id AND revoked_at IS NULL;

-- name: TouchNodeToken :exec
UPDATE node_tokens SET last_used_at = CAST(@now AS INTEGER)
WHERE id = @id AND (last_used_at IS NULL OR last_used_at <= CAST(@before AS INTEGER));

-- name: CountActiveDispatchesOfNode :one
SELECT count(*) FROM dispatches WHERE node_id = @node_id AND status IN (sqlc.slice(statuses));

-- name: CountActiveDispatchesPerNode :many
-- The unsettled Dispatches of each node, with the sum of their requests (issue #731).
SELECT node_id, count(*) AS n, CAST(sum(cpu_millis) AS INTEGER) AS cpu_millis,
       CAST(sum(memory_bytes) AS INTEGER) AS memory_bytes
FROM dispatches WHERE status IN (sqlc.slice(statuses)) GROUP BY node_id;

-- name: ListRecentActiveDispatches :many
-- The unsettled Dispatches made since a time, with their requests (issue #2287 part 5): placement counts each at its
-- estimate until its node has measured a whole StatsWindow after it was made.
SELECT node_id, created_at, cpu_millis, memory_bytes
FROM dispatches WHERE created_at > @since AND status IN (sqlc.slice(statuses));

-- name: ListAccountsInWorkers :many
-- The accounts the unsettled Dispatches of a runtime's Conversations run under, one row per Dispatch (issue #1956): an
-- Antigravity account runs at most agyWorkersPerAccount agy workers at once, on any node (owner, 2026-12-05; #2067),
-- and the model gateway counts it busy meanwhile.
SELECT c.account_ref
FROM dispatches d
JOIN conversations c ON c.id = d.conversation_id
WHERE c.runtime = @runtime AND d.status IN (sqlc.slice(statuses))
ORDER BY c.account_ref;

-- name: CountActiveDispatchesPerBot :many
-- The unsettled Dispatches of each Bot's Runs (issue #660), the Bot found as runBotGives finds it: the Run's own,
-- else, for a Run a coordinator made in a chat, that chat's; '' for the owner's Runs without a Bot.
SELECT CAST(coalesce(r.bot_id, CASE WHEN r.coordinator_token_id IS NOT NULL THEN c.bot_id END, '') AS TEXT) AS bot,
       count(*) AS n
FROM dispatches d
JOIN tasks t ON t.id = d.task_id
JOIN runs r ON r.id = t.run_id
LEFT JOIN chats c ON c.id = r.chat_id
WHERE d.status IN (sqlc.slice(statuses))
GROUP BY 1;

-- name: InsertAccount :exec
INSERT INTO accounts (id, runtime, label, status, position, created_at, updated_at, freed_at)
VALUES (@id, @runtime, @label, 'active',
        (SELECT coalesce(max(position), 0) + 1 FROM accounts WHERE runtime = @runtime), @now, @now, @now);

-- name: GetAccount :one
SELECT * FROM accounts WHERE id = @id;

-- name: ListAccounts :many
SELECT * FROM accounts ORDER BY runtime, position, id;

-- name: GetAccountByExternalID :one
SELECT * FROM accounts
WHERE runtime = @runtime AND external_id = @external_id AND lower(coalesce(email, '')) = lower(@email);

-- name: InsertLoginAccount :exec
INSERT INTO accounts (id, runtime, label, status, position, external_id, email, plan, project, secret_ref,
                      created_at, updated_at, freed_at)
VALUES (@id, @runtime, @label, 'active',
        (SELECT coalesce(max(position), 0) + 1 FROM accounts WHERE runtime = @runtime),
        @external_id, @email, @plan, @project, @secret_ref, @now, @now, @now);

-- name: SetAccountIdentity :execrows
UPDATE accounts SET updated_at = @now, email = @email, plan = @plan WHERE id = @id;

-- name: SetAccountLogin :execrows
-- A sign-in again: the account may serve again from now (freed_at, issue #1424).
UPDATE accounts SET updated_at = @now, freed_at = @now, email = @email, plan = @plan, project = @project
WHERE id = @id;

-- name: SetVerificationLogin :execrows
UPDATE accounts
SET updated_at = @now, verify_login_version = @version,
    verify_url = NULL, verify_message = NULL, verify_asked_at = NULL, verify_failures = 0, verify_retry_at = NULL
WHERE id = @id AND verify_login_version < @version;

-- name: SetAccountAppeal :execrows
-- Google suspended the account for its terms and named a link to appeal it (issue #1841). The link shares the
-- account's one "link Google gave" column, and the newest link Google gave is the one kept, as OmniRoute records
-- whichever verification or appeal link came last (open-sse/handlers/chatCore/antigravityVerificationState.ts:34-48;
-- review of PR #1862): an appeal replaces a verification mark, whose next try no longer matters once Google has
-- suspended the account.
UPDATE accounts SET updated_at = @now, verify_url = @appeal_url,
    verify_message = NULL, verify_asked_at = NULL, verify_failures = 0, verify_retry_at = NULL
WHERE id = @id;

-- name: ClearAccountAppeal :execrows
-- A call under the account worked again: the appeal link it was shown with is forgotten (issue #1841), only while it
-- is still the link the call's token was read with, so a call that started before a newer appeal cannot erase it, as
-- OmniRoute compares inside its merge (open-sse/handlers/chatCore/antigravityVerificationState.ts:64-71).
UPDATE accounts SET updated_at = @now, verify_url = NULL
WHERE id = @id AND verify_asked_at IS NULL AND verify_url = @url;

-- name: ClaimAccountVerificationRetry :execrows
UPDATE accounts SET updated_at = @now, verify_failures = verify_failures + 1, verify_retry_at = @next_retry_at
WHERE id = @id AND verify_login_version <= @version AND verify_asked_at IS NOT NULL
    AND verify_retry_at = @previous_retry_at AND verify_retry_at <= @now;

-- name: SetAccountVerification :execrows
-- Google asked for the account to be verified (issue #822).
UPDATE accounts
SET updated_at = @now, verify_url = @verify_url, verify_message = @verify_message, verify_asked_at = @verify_asked_at,
    verify_failures = @verify_failures, verify_retry_at = @verify_retry_at
WHERE id = @id AND verify_login_version <= @version;

-- name: ClearAccountVerification :execrows
-- A call under the account succeeded: Google no longer asks, and the rest it caused ends (freed_at, issue #1424).
UPDATE accounts
SET updated_at = @now, freed_at = @now, verify_url = NULL, verify_message = NULL, verify_asked_at = NULL, verify_failures = 0,
    verify_retry_at = NULL
WHERE id = @id AND verify_login_version <= @version AND verify_asked_at IS NOT NULL;

-- name: AccountLabelTaken :one
SELECT EXISTS (SELECT 1 FROM accounts WHERE runtime = @runtime AND label = @label);

-- name: SetAccountExternalID :execrows
-- A login takes over an account recorded under a former vendor id.
UPDATE accounts SET external_id = @external_id WHERE id = @id;

-- name: SetAccountRefresh :execrows
UPDATE accounts
SET updated_at = @now, refresh_failures = @refresh_failures, refresh_retry_at = @refresh_retry_at,
    refresh_error = @refresh_error
WHERE id = @id;

-- name: DeleteLoginAccount :execrows
DELETE FROM accounts WHERE id = @id AND secret_ref IS NOT NULL;

-- name: ListAccountLabelsBySecretRef :many
SELECT runtime, label FROM accounts WHERE secret_ref = @secret_ref ORDER BY runtime, label;

-- name: SetAccountStatus :execrows
-- The owner's switch. Turning an account on also ends what took it off for a cause only he ends (off_code, issue
-- #1414); turning it off keeps that. An account enabled again may serve again from now (freed_at, issue #1424).
UPDATE accounts
SET updated_at = @now, status = @status,
    freed_at = CASE WHEN @status = 'active' AND status <> 'active' THEN @now ELSE freed_at END,
    off_code = CASE WHEN @status = 'active' THEN NULL ELSE off_code END,
    off_reason = CASE WHEN @status = 'active' THEN NULL ELSE off_reason END,
    off_at = CASE WHEN @status = 'active' THEN NULL ELSE off_at END
WHERE id = @id;

-- name: TakeWorkspaceOff :many
-- ChatGPT deactivated a workspace (issue #1414): every account of the runtime with the vendor's id, not already taken
-- off for a cause, is taken out of use with why, in one write, as sub2api stops every account of one
-- chatgpt_account_id at once (openai_team_linked_error.go). Those it took off are returned.
UPDATE accounts
SET updated_at = @now, status = 'disabled', off_code = @off_code, off_reason = @off_reason, off_at = @now
WHERE runtime = @runtime AND off_code IS NULL
  AND (id = @id OR (CAST(@external_id AS TEXT) <> '' AND external_id = CAST(@external_id AS TEXT)))
RETURNING id;

-- name: TakeAccountOff :execrows
-- The vendor refused one account for good (issue #1763): it alone is taken out of use with why, unless a cause
-- already took it off, which keeps its time and words. Only while the token set it refused is still the account's
-- current one: a refusal of a version the owner signed in over records nothing, as the vault marks only the version
-- that failed (vault.MarkLoginRequired) and a git host Connection keeps an identity only while the secret version it
-- was read with is current (hosts.sql, SetConnectionGitIdentity).
UPDATE accounts
SET updated_at = @now, status = 'disabled', off_code = @off_code, off_reason = @off_reason, off_at = @now
WHERE accounts.id = @id AND accounts.runtime = @runtime AND accounts.off_code IS NULL
  AND EXISTS (SELECT 1 FROM secrets JOIN secret_versions v ON v.id = secrets.current_version_id
              WHERE secrets.name = @secret_name AND v.version_number = @version);

-- name: TakeAccountOffSince :execrows
-- A worker's run found its account refused for good (issue #2401): it alone is taken out of use with why, unless a
-- cause already took it off, or the owner signed it in again or turned it on since the run began (freed_at).
UPDATE accounts
SET updated_at = @now, status = 'disabled', off_code = @off_code, off_reason = @off_reason, off_at = @now
WHERE accounts.id = @id AND accounts.runtime = @runtime AND accounts.off_code IS NULL AND accounts.status = 'active'
  AND (accounts.freed_at IS NULL OR accounts.freed_at <= @since);

-- name: ListAccountsOff :many
-- The accounts of a runtime taken off for a cause with the vendor's id, or the one account when it has none.
SELECT id, label, off_at FROM accounts
WHERE runtime = @runtime AND off_code IS NOT NULL
  AND (id = @id OR (CAST(@external_id AS TEXT) <> '' AND external_id = CAST(@external_id AS TEXT)))
ORDER BY position, id;

-- name: SetAccountPosition :execrows
UPDATE accounts SET updated_at = @now, position = @position WHERE id = @id;

-- name: InsertTokenAccount :exec
-- An account whose pasted token the control plane keeps for the gateway (issues #150, #381).
INSERT INTO accounts (id, runtime, label, status, position, secret_ref, created_at, updated_at, freed_at)
VALUES (@id, @runtime, @label, 'active',
        (SELECT coalesce(max(position), 0) + 1 FROM accounts WHERE runtime = @runtime),
        @secret_ref, @now, @now, @now);

-- name: CountAccountsFreeAfter :one
-- Active accounts of a runtime that a worker can run under, with no cooldown lasting past @after.
SELECT count(*) FROM accounts a
WHERE a.runtime = @runtime AND a.status = 'active' AND a.secret_ref IS NULL
  AND NOT EXISTS (SELECT 1 FROM account_cooldowns c
                  WHERE c.runtime = a.runtime AND c.account_ref = a.id AND c.until > @after);

-- name: ListActiveCooldowns :many
-- Named columns: a Go migration step schedules on a database from before the revision column (issue #1438).
SELECT runtime, account_ref, until, reason, code FROM account_cooldowns WHERE until > @now;

-- name: ListActiveGroupCooldowns :many
SELECT runtime, account_ref, quota_group, until, reason, code FROM account_group_cooldowns WHERE until > @now;

-- name: CountAccountsFreeAfterForGroup :one
-- Active accounts of a runtime that a worker can run under, with no account-wide or matching-group cooldown lasting past @after.
SELECT count(*) FROM accounts a
WHERE a.runtime = @runtime AND a.status = 'active'
  AND NOT EXISTS (SELECT 1 FROM account_cooldowns c
                  WHERE c.runtime = a.runtime AND c.account_ref = a.id AND c.until > @after)
  AND NOT EXISTS (SELECT 1 FROM account_group_cooldowns g
                  WHERE g.runtime = a.runtime AND g.account_ref = a.id AND g.quota_group = @quota_group AND g.until > @after);

-- name: ListSchedulableTasks :many
-- Ready Tasks of open Runs, oldest Run first, then by position, each with its Run, read once for the pass (issue
-- #1586). A Task whose not_before a rate limit set (its last Dispatch failed rate_limited) is listed while it waits:
-- an account freed since, or an earlier entry of its chain, may end the wait (issue #1424; scheduler.heldByNotBefore).
-- A back-off after another failure is not.
SELECT t.id AS task_id, sqlc.embed(r) FROM tasks t JOIN runs r ON r.id = t.run_id
WHERE t.status = 'ready' AND r.status = 'open' AND t.cancel_requested_at IS NULL
  AND (t.not_before IS NULL OR t.not_before <= CAST(@now AS INTEGER)
       OR (SELECT d.failure_class FROM dispatches d WHERE d.task_id = t.id
           ORDER BY d.created_at DESC, d.rowid DESC LIMIT 1) = 'rate_limited')
ORDER BY r.created_at, r.id, t.position;

-- name: CountTaskEscalationsSince :one
SELECT count(*) FROM events
WHERE task_id = @task_id AND kind = 'escalation' AND json_extract(payload, '$.kind') = CAST(@kind AS TEXT)
  AND created_at >= @since;

-- name: RenameNode :execrows
UPDATE nodes SET updated_at = @now, name = @name WHERE id = @id AND status <> 'deleted';

-- name: ListUnansweredGatewayDispatches :many
-- The models of the gateway's unsettled Dispatches that no request of has been answered yet, with when the latest
-- of them was made: a Task let past a stale wait asks alone (issue #1424).
SELECT d.model, CAST(max(d.created_at) AS INTEGER) AS created_at
FROM dispatches d JOIN conversations c ON c.id = d.conversation_id
WHERE d.status IN (sqlc.slice(statuses)) AND c.account_ref = 'gateway' AND d.model IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM gateway_keys k JOIN gateway_usage u ON u.key_id = k.id WHERE k.dispatch_id = d.id)
GROUP BY d.model;

-- name: ConversationAnswered :one
-- Whether a model answered any request of a Conversation's Dispatches: a gateway request it did not refuse itself
-- (no_account), or tokens kept once the request rows were purged (issue #1424).
SELECT EXISTS (
    SELECT 1 FROM dispatches d
    WHERE d.conversation_id = @conversation_id
      AND (EXISTS (SELECT 1 FROM gateway_keys k JOIN gateway_usage u ON u.key_id = k.id
                   WHERE k.dispatch_id = d.id AND u.outcome <> 'no_account' AND u.source = 'gateway')
           OR EXISTS (SELECT 1 FROM dispatch_usage du
                      WHERE du.dispatch_id = d.id AND du.prompt_tokens + du.completion_tokens > 0)));

-- name: ListAnsweredGatewayModels :many
-- When each named model last answered a request of a gateway Dispatch made since @since: a stale wait it answered after
-- is over for every Task (issue #1424). CROSS JOIN keeps SQLite's order, so that it reads the Dispatches and finds
-- their usage by its index; it read all of gateway_usage first (issue #1511;
-- https://www.sqlite.org/optoverview.html#manual_control_of_query_plans_using_cross_join). Each key's newest answer is
-- the first one found from the end of gateway_usage_key, whose other requests are not read (issue #2921). Filtering
-- d.model IN (sqlc.slice('models')) keeps SQLite from looking up keys and usage of non-cooling models (issue #2972).
-- @since comes before the slice because sqlc numbers a parameter after a slice by its place in the query. The models
-- with no answer are left out outside the subquery: a HAVING computes the aggregate a second time for each key (issue
-- #2928). Its LIMIT, which takes every row, keeps SQLite from pushing the condition back into it as that HAVING
-- (https://www.sqlite.org/optoverview.html#the_push_down_optimization).
SELECT answered.model, answered.answered_at
FROM (
    SELECT d.model, CAST(max((
        SELECT u.created_at FROM gateway_usage u
        WHERE u.key_id = k.id AND u.outcome = 'ok' AND u.source = 'gateway'
        ORDER BY u.created_at DESC LIMIT 1
    )) AS INTEGER) AS answered_at
    FROM dispatches d CROSS JOIN gateway_keys k ON k.dispatch_id = d.id
    WHERE d.created_at >= CAST(@since AS INTEGER) AND d.model IS NOT NULL AND d.model IN (sqlc.slice('models'))
    GROUP BY d.model
    LIMIT -1
) AS answered
WHERE answered.answered_at IS NOT NULL;

-- name: MarkAccountFreed :exec
-- The account may serve again from now: its rest ended early (issue #1438), which makes the waits stored before it
-- stale (freed_at, issue #1424).
UPDATE accounts SET freed_at = @now WHERE id = @id;

-- name: ListLoginRequiredAccounts :many
-- The accounts whose saved login the vendor refused for good (vault.MarkLoginRequired): placement keeps them out of
-- use until the owner signs in again, which writes a new secret version and clears the mark (issue #2724).
SELECT a.id FROM accounts a
JOIN secrets s ON a.secret_ref = 'vault:' || s.name
WHERE s.login_required_at IS NOT NULL;
