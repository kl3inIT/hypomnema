-- The earlier thinking blocks Claude left unread on a request because the history before them changed (issue #2528):
-- the thinking_dropped entries of its answer's input_transformations. NULL for a request whose answer named none
-- (another vendor, an answer without the thinking-binding beta) and for every row before this column; 0 when Claude
-- read the whole history.

-- +goose Up
ALTER TABLE gateway_usage ADD COLUMN thinking_dropped INTEGER;

-- +goose Down
ALTER TABLE gateway_usage DROP COLUMN thinking_dropped;
