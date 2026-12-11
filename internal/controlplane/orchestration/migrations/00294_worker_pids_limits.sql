-- A profile's own limit of tasks (processes and threads) for each of its workers, from its YAML's limits.pids (issue
-- #2576); NULL: the node's default, memlimit.DefaultTasksMax.

-- +goose Up
ALTER TABLE profile_versions ADD COLUMN pids_limit INTEGER CHECK (pids_limit > 0);

-- +goose Down
ALTER TABLE profile_versions DROP COLUMN pids_limit;
