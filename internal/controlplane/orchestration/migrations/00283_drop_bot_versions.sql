-- Remove unused Bot versions table (issue #2465, owner decision 2026-12-09).
-- +goose Up
DROP TABLE IF EXISTS bot_versions;

-- +goose Down
CREATE TABLE bot_versions (
    id            TEXT    NOT NULL PRIMARY KEY,
    bot_id        TEXT    NOT NULL REFERENCES bots (id) ON DELETE CASCADE,
    version       INTEGER NOT NULL CHECK (version > 0),
    settings      TEXT    NOT NULL,
    source        TEXT    NOT NULL CHECK (source IN ('save', 'restore', 'undo', 'before_versions')),
    saved_by      TEXT    CHECK (saved_by IN ('owner', 'main_bot')),
    chat_id       TEXT,
    restored_from TEXT,
    created_at    INTEGER NOT NULL,
    UNIQUE (bot_id, version)
) STRICT;
