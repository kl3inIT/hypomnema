-- A Dispatch whose worker lost its shim while live processes remain in its verified scope and its stop is not proven
-- (issue #2576, item 6): the board's "worker lost, stop not proven" state, kept beside the Dispatch's lifecycle status
-- rather than reusing running or failed. worker_lost_at is when the node first said so, worker_lost_processes the
-- scope's live count on the last heartbeat, and worker_lost_alerted_at when the owner was told, so a later heartbeat
-- or a control-plane restart never tells him again. Nothing ends: only a proven stop ends such a worker (#1705).

-- +goose Up
ALTER TABLE dispatches ADD COLUMN worker_lost_at INTEGER;
ALTER TABLE dispatches ADD COLUMN worker_lost_processes INTEGER CHECK (worker_lost_processes >= 0);
ALTER TABLE dispatches ADD COLUMN worker_lost_alerted_at INTEGER;

-- +goose Down
ALTER TABLE dispatches DROP COLUMN worker_lost_at;
ALTER TABLE dispatches DROP COLUMN worker_lost_processes;
ALTER TABLE dispatches DROP COLUMN worker_lost_alerted_at;
