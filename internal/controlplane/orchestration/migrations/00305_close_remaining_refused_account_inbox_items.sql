-- Close any remaining non-closed "Account refused" Inbox items as done (issue #2813): migration 00303 matched only
-- state = 'open', leaving items in doing, review, or proposed (non-closed per inboxstore.Closed). Clears work_* and
-- approval_id as todos's CHECK constraints (00244_look_around.sql) and inboxstore's changeTx require for a done item.

-- +goose Up
CREATE TEMP TABLE refused_account_todos AS
SELECT id, revision, state
FROM todos
WHERE state NOT IN ('done', 'dropped', 'duplicate')
  AND source_kind = 'account'
  AND idempotency_hash = 'account'
  AND idempotency_key LIKE 'hypomnema:account:%'
  AND title LIKE 'Account refused: %';

INSERT INTO todo_events (todo_id, at, revision, actor_kind, actor, kind, before, after)
SELECT id, CAST(unixepoch('subsec') * 1000 AS INTEGER), revision + 1, 'system', 'accounts', 'state',
       json_object('state', state),
       json_object('state', 'done', 'reason', 'Refused accounts are shown on the Models page without an Inbox item.')
FROM refused_account_todos;

UPDATE todos
SET revision = revision + 1,
    state = 'done',
    snoozed_until = NULL,
    work_attempt = NULL,
    work_kind = NULL,
    work_id = NULL,
    work_bot = NULL,
    work_started_at = NULL,
    approval_id = NULL,
    done_by_kind = NULL,
    done_by = NULL,
    recorded_by_kind = 'system',
    recorded_by = 'accounts',
    closed_how = NULL,
    close_reason = 'Refused accounts are shown on the Models page without an Inbox item.',
    closed_at = CAST(unixepoch('subsec') * 1000 AS INTEGER),
    updated_at = CAST(unixepoch('subsec') * 1000 AS INTEGER)
WHERE id IN (SELECT id FROM refused_account_todos);

DROP TABLE refused_account_todos;

-- +goose Down
-- Refused-account notices closed by this one-off cleanup stay done, with their events.
SELECT 1;
