-- What the owner sees of a Bot's question (issue #2250, part 3). row_seq is the line of the asking chat that shows the
-- ask, which pi is never given (to_coordinator = 0); the question's own line in the work chat is asked_seq.
-- work_chat no longer references chats: a deleted work chat leaves its ask, with work_chat '', so the asking chat's
-- row keeps its state and its open stream is sent it. SQLite drops a foreign key only by rebuilding the table.

-- +goose Up
CREATE TABLE bot_asks_new (
    id         TEXT    NOT NULL PRIMARY KEY,
    from_bot   TEXT    NOT NULL,
    from_chat  TEXT    NOT NULL REFERENCES chats (id) ON DELETE CASCADE,
    to_bot     TEXT    NOT NULL,
    work_chat  TEXT    NOT NULL,
    question   TEXT    NOT NULL,
    asked_seq  INTEGER NOT NULL,
    chain_seq  INTEGER NOT NULL DEFAULT 0,
    answer     TEXT    NOT NULL DEFAULT '',
    answer_seq INTEGER,
    state      TEXT    NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'answered', 'failed', 'stopped')),
    created_at INTEGER NOT NULL,
    settled_at INTEGER,
    row_seq    INTEGER
);

INSERT INTO bot_asks_new (id, from_bot, from_chat, to_bot, work_chat, question, asked_seq, chain_seq, answer,
                          answer_seq, state, created_at, settled_at)
SELECT id, from_bot, from_chat, to_bot, work_chat, question, asked_seq, chain_seq, answer, answer_seq, state,
       created_at, settled_at
FROM bot_asks;

DROP INDEX bot_asks_from_chat;
DROP INDEX bot_asks_work_chat;
DROP INDEX bot_asks_open;
DROP TABLE bot_asks;
ALTER TABLE bot_asks_new RENAME TO bot_asks;

CREATE UNIQUE INDEX bot_asks_open ON bot_asks (from_chat, to_bot) WHERE state = 'pending';
CREATE INDEX bot_asks_work_chat ON bot_asks (work_chat);
CREATE INDEX bot_asks_from_chat ON bot_asks (from_chat, created_at);

-- +goose Down
CREATE TABLE bot_asks_old (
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

INSERT INTO bot_asks_old (id, from_bot, from_chat, to_bot, work_chat, question, asked_seq, chain_seq, answer,
                          answer_seq, state, created_at, settled_at)
SELECT id, from_bot, from_chat, to_bot, work_chat, question, asked_seq, chain_seq, answer, answer_seq, state,
       created_at, settled_at
FROM bot_asks
WHERE work_chat IN (SELECT id FROM chats);

DROP INDEX bot_asks_from_chat;
DROP INDEX bot_asks_work_chat;
DROP INDEX bot_asks_open;
DROP TABLE bot_asks;
ALTER TABLE bot_asks_old RENAME TO bot_asks;

CREATE UNIQUE INDEX bot_asks_open ON bot_asks (from_chat, to_bot) WHERE state = 'pending';
CREATE INDEX bot_asks_work_chat ON bot_asks (work_chat);
CREATE INDEX bot_asks_from_chat ON bot_asks (from_chat, created_at);
