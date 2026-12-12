-- What kind of request a usage row is (issue #2661), so that a check of the efforts workers were launched with counts
-- their turns only: 'turn' for an agent's turn, a client's request that offers its tools, or a worker's reported turn;
-- 'side' for a client's request that offers none (a title, a compaction's summary); 'internal' for the control plane's
-- own call. Empty for the rows before it and for a request that is not a model's turn (speech, an image, a search).

-- +goose Up
ALTER TABLE gateway_usage ADD COLUMN request_kind TEXT NOT NULL DEFAULT ''
    CHECK (request_kind IN ('', 'turn', 'side', 'internal'));

-- +goose Down
ALTER TABLE gateway_usage DROP COLUMN request_kind;
