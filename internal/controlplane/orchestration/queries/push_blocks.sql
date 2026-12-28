-- Work that is blocked, or finished and waiting, and what of it was told (issue #3023; migration push_blocked).

-- name: PushSettings :one
SELECT * FROM push_settings WHERE id = 1;

-- name: SetPushBlocked :exec
UPDATE push_settings SET blocked = @blocked WHERE id = 1;

-- name: StartPushBlocks :exec
UPDATE push_settings SET blocked_from = @now WHERE id = 1 AND blocked_from IS NULL;

-- name: ListPushBlocks :many
SELECT * FROM push_blocks ORDER BY cause, since, subject;

-- name: PutPushBlock :exec
INSERT INTO push_blocks (cause, subject, mark, item, bot_id, reason, since, cleared_at, told_at, told_before)
VALUES (@cause, @subject, @mark, @item, @bot_id, @reason, @since, @cleared_at, @told_at, @told_before)
ON CONFLICT (cause, subject) DO UPDATE SET
    mark = excluded.mark, item = excluded.item, bot_id = excluded.bot_id, reason = excluded.reason,
    since = excluded.since, cleared_at = excluded.cleared_at, told_at = excluded.told_at,
    told_before = excluded.told_before;

-- name: DeletePushBlock :exec
DELETE FROM push_blocks WHERE cause = @cause AND subject = @subject;

-- name: ForgetDroppedPushBlocks :exec
-- A notice was dropped unsent because nothing of it was blocked at that moment: what it marked told is as it was
-- before.
UPDATE push_blocks SET told_at = told_before
WHERE EXISTS (SELECT 1 FROM push_outbox o
              WHERE o.seq = @seq AND o.kind = 'blocked' AND o.item_id = push_blocks.item
                AND o.created_at = push_blocks.told_at);

-- name: PushBlockTasks :many
-- The Tasks the 'wait' rows name, as they are now.
SELECT b.subject, t.status, CAST(t.cancel_requested_at IS NOT NULL OR r.status <> 'open' AS INTEGER) AS ending
FROM push_blocks b JOIN tasks t ON t.id = b.subject JOIN runs r ON r.id = t.run_id
WHERE b.cause = 'wait';

-- name: FailedTurns :many
-- The chats whose newest failed turn the Bot wrote nothing after, with that failure (SQLite takes the bare columns
-- from the row of max()) and the Bot's last message before it, which names the stretch of failures. A work chat's
-- failure goes to the Bot that asked, and a compaction the owner asked for failed in front of him.
SELECT c.id AS chat_id, c.bot_id, c.title, CAST(c.turn_started_at IS NOT NULL AS INTEGER) AS running, f.text,
       CAST(max(f.seq) AS INTEGER) AS seq, f.created_at,
       CAST(coalesce((SELECT b.seq FROM chat_messages b
                      WHERE b.chat_id = c.id AND b.role = 'coordinator' ORDER BY b.seq DESC LIMIT 1), 0) AS INTEGER) AS mark
FROM chat_messages f JOIN chats c ON c.id = f.chat_id
WHERE f.kind = 'failed' AND f.created_at >= @since AND c.consult = 0
  AND substr(f.text, 1, length(CAST(@compaction AS TEXT))) <> CAST(@compaction AS TEXT)
  AND NOT EXISTS (SELECT 1 FROM chat_messages n WHERE n.chat_id = f.chat_id AND n.seq > f.seq AND n.role = 'coordinator')
GROUP BY c.id
ORDER BY f.created_at, c.id;

-- name: StalledTasks :many
SELECT t.id AS task_id, coalesce(t.title, '') AS title, CAST(d.stalled_at AS INTEGER) AS stalled_at, sqlc.embed(r)
FROM dispatches d JOIN tasks t ON t.id = d.task_id JOIN runs r ON r.id = t.run_id
WHERE d.status = 'running' AND d.stalled_at IS NOT NULL
ORDER BY d.stalled_at, t.id;

-- name: OpenRunPullRequests :many
-- The pull requests of the open Runs' Dispatches that the last read found open, the Dispatch made last first. A row
-- a later read of another Dispatch contradicts is stale: only the newest Dispatch of a Run is read again.
SELECT l.url, l.head, l.head_at, l.green_at, l.read_at, t.id AS task_id, t.push_branch, t.push_repo, sqlc.embed(r)
FROM runs r CROSS JOIN tasks t ON t.run_id = r.id
CROSS JOIN dispatches d ON d.task_id = t.id
CROSS JOIN pull_request_lookups l ON l.dispatch_id = d.id
WHERE r.status = 'open' AND l.url <> '' AND l.state = 'open'
  AND NOT EXISTS (SELECT 1 FROM pull_request_lookups n
                  WHERE n.url = l.url COLLATE NOCASE AND n.url <> '' AND n.read_at > l.read_at
                    AND n.state NOT IN ('', 'open'))
ORDER BY d.created_at DESC, d.id DESC;
