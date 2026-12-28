-- The push that work is blocked, or finished and waiting (issue #3023). It has no item of its own as the other four
-- kinds have: push_blocks keeps what was told of, so that a restart neither loses nor doubles a notice.
--
-- A row is one thing blocked now: a chat ('turn'), a Task ('wait', 'stalled') or a pull request ('review_limit',
-- 'finished'). item is the notice it belongs to (push_outbox.item_id): 12 Tasks of one Bot waiting for one reason are
-- 12 rows of one item. told_at is NULL until its notice is queued, and 0 for one never told of: it was blocked for its
-- whole wait before this version started, or came while the switch was off. A finished pull request named again in a
-- later notice takes its time. told_before is what told_at was before the newest notice, put back when that one is
-- dropped unsent. cleared_at is when a Task that was told of stopped waiting; the other causes delete the row then.
--
-- push_settings.blocked is the owner's switch; blocked_from is when this version first ran.

-- +goose Up
CREATE TABLE push_outbox_new (
    seq        INTEGER PRIMARY KEY AUTOINCREMENT,
    kind       TEXT    NOT NULL CHECK (kind IN ('question', 'approval', 'connection_request', 'todo', 'blocked')),
    item_id    TEXT    NOT NULL,
    created_at INTEGER NOT NULL,
    UNIQUE (kind, item_id)
) STRICT;
INSERT INTO push_outbox_new (seq, kind, item_id, created_at) SELECT seq, kind, item_id, created_at FROM push_outbox;
DROP TABLE push_outbox;
ALTER TABLE push_outbox_new RENAME TO push_outbox;

CREATE TABLE push_blocks (
    cause      TEXT    NOT NULL CHECK (cause IN ('turn', 'wait', 'stalled', 'review_limit', 'finished')),
    subject    TEXT    NOT NULL,
    mark       TEXT    NOT NULL DEFAULT '',
    item       TEXT    NOT NULL,
    bot_id     TEXT    NOT NULL DEFAULT '',
    reason     TEXT    NOT NULL DEFAULT '',
    since      INTEGER NOT NULL,
    cleared_at INTEGER,
    told_at    INTEGER,
    told_before INTEGER,
    PRIMARY KEY (cause, subject)
) STRICT;

CREATE TABLE push_settings (
    id           INTEGER NOT NULL PRIMARY KEY CHECK (id = 1),
    blocked      INTEGER NOT NULL DEFAULT 1 CHECK (blocked IN (0, 1)),
    blocked_from INTEGER
) STRICT;
INSERT INTO push_settings (id) VALUES (1);

-- The failed turns of the last days, read every minute.
CREATE INDEX chat_messages_failed ON chat_messages (created_at, chat_id) WHERE kind = 'failed';

-- The head the last read saw, when a read first saw it, and since when the checks passed at it without a break.
ALTER TABLE pull_request_lookups ADD COLUMN head TEXT NOT NULL DEFAULT '';
ALTER TABLE pull_request_lookups ADD COLUMN head_at INTEGER;
ALTER TABLE pull_request_lookups ADD COLUMN green_at INTEGER;

-- +goose Down
ALTER TABLE pull_request_lookups DROP COLUMN green_at;
ALTER TABLE pull_request_lookups DROP COLUMN head_at;
ALTER TABLE pull_request_lookups DROP COLUMN head;
DROP INDEX chat_messages_failed;
DROP TABLE push_settings;
DROP TABLE push_blocks;

CREATE TABLE push_outbox_old (
    seq        INTEGER PRIMARY KEY AUTOINCREMENT,
    kind       TEXT    NOT NULL CHECK (kind IN ('question', 'approval', 'connection_request', 'todo')),
    item_id    TEXT    NOT NULL,
    created_at INTEGER NOT NULL,
    UNIQUE (kind, item_id)
) STRICT;
INSERT INTO push_outbox_old (seq, kind, item_id, created_at)
SELECT seq, kind, item_id, created_at FROM push_outbox WHERE kind <> 'blocked';
DROP TABLE push_outbox;
ALTER TABLE push_outbox_old RENAME TO push_outbox;
