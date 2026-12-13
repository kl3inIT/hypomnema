-- The worker's own memory ceiling learned from its (profile, repo)'s recent peaks (issue #2700), as Nomad keeps a
-- task's memory_max apart from the memory it is placed by: the offer sends it as the scope's MemoryMax when the
-- profile sets no limits.memory. NULL for the node's default.

-- +goose Up
ALTER TABLE dispatches ADD COLUMN memory_max_bytes INTEGER;

-- +goose Down
ALTER TABLE dispatches DROP COLUMN memory_max_bytes;
