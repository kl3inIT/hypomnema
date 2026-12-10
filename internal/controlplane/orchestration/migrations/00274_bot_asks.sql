-- A Bot asks another Bot (issue #2250, part 2). chats.consult marks a work chat: the chat a Bot answers another Bot's
-- question in, set when it is made and never cleared. bot_asks is one ask: the asking chat, the asked Bot and the work
-- chat that answers it, until it settles. The work chat and the asking chat reference chats with ON DELETE CASCADE:
-- deleting the asking chat removes its asks and leaves the work chat as a consult chat of the asked Bot.

-- +goose Up
ALTER TABLE chats ADD COLUMN consult INTEGER NOT NULL DEFAULT 0;

CREATE TABLE bot_asks (
    id         TEXT    NOT NULL PRIMARY KEY,
    from_bot   TEXT    NOT NULL,
    from_chat  TEXT    NOT NULL REFERENCES chats (id) ON DELETE CASCADE,
    to_bot     TEXT    NOT NULL,
    work_chat  TEXT    NOT NULL REFERENCES chats (id) ON DELETE CASCADE,
    question   TEXT    NOT NULL,
    asked_seq  INTEGER NOT NULL,
    chain_seq  INTEGER NOT NULL DEFAULT 0,
    answer     TEXT    NOT NULL DEFAULT '',
    answer_seq INTEGER,
    state      TEXT    NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'answered', 'failed', 'stopped')),
    created_at INTEGER NOT NULL,
    settled_at INTEGER
);

CREATE UNIQUE INDEX bot_asks_open ON bot_asks (from_chat, to_bot) WHERE state = 'pending';
CREATE INDEX bot_asks_work_chat ON bot_asks (work_chat);
CREATE INDEX bot_asks_from_chat ON bot_asks (from_chat, created_at);

-- +goose Down
DROP INDEX bot_asks_from_chat;
DROP INDEX bot_asks_work_chat;
DROP INDEX bot_asks_open;
DROP TABLE bot_asks;
ALTER TABLE chats DROP COLUMN consult;
