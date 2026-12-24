-- +goose Up
-- The scheduler reads the VPA's resource samples before it takes the writer, and reads them again in its transaction
-- when this version moved in between (issue #2921; Gitea's action_tasks_version, models/actions/tasks_version.go).
-- The triggers cover every column ListRecentDispatchResourceSamples reads, whoever writes it: a column added to that
-- query needs one, and so does a migration that rebuilds one of these tables, which drops its triggers. A parent row
-- cannot be deleted while a Dispatch refers to it, except a node, which dispatches.node_id does not reference.
CREATE TABLE resource_sample_version (
    id      INTEGER PRIMARY KEY CHECK (id = 1),
    version INTEGER NOT NULL
);

INSERT INTO resource_sample_version (id, version) VALUES (1, 0);

-- +goose StatementBegin
CREATE TRIGGER resource_sample_dispatch_insert AFTER INSERT ON dispatches
WHEN NEW.settled_at IS NOT NULL
BEGIN
    UPDATE resource_sample_version SET version = version + 1 WHERE id = 1;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER resource_sample_dispatch_delete AFTER DELETE ON dispatches
WHEN OLD.settled_at IS NOT NULL
BEGIN
    UPDATE resource_sample_version SET version = version + 1 WHERE id = 1;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER resource_sample_dispatch_update AFTER UPDATE OF task_id, node_id, profile_version_id, started_at, settled_at, waited_ms, memory_bytes, memory_peak_bytes, cpu_usec, result, memory_max_bytes, declined_low_disk
    ON dispatches
WHEN (OLD.settled_at IS NOT NULL OR NEW.settled_at IS NOT NULL)
  AND (OLD.task_id IS NOT NEW.task_id
    OR OLD.node_id IS NOT NEW.node_id
    OR OLD.profile_version_id IS NOT NEW.profile_version_id
    OR OLD.started_at IS NOT NEW.started_at
    OR OLD.settled_at IS NOT NEW.settled_at
    OR OLD.waited_ms IS NOT NEW.waited_ms
    OR OLD.memory_bytes IS NOT NEW.memory_bytes
    OR OLD.memory_peak_bytes IS NOT NEW.memory_peak_bytes
    OR OLD.cpu_usec IS NOT NEW.cpu_usec
    OR OLD.result IS NOT NEW.result
    OR OLD.memory_max_bytes IS NOT NEW.memory_max_bytes
    OR OLD.declined_low_disk IS NOT NEW.declined_low_disk)
BEGIN
    UPDATE resource_sample_version SET version = version + 1 WHERE id = 1;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER resource_sample_task_update AFTER UPDATE OF run_id, profile, push_repo
    ON tasks
WHEN OLD.run_id IS NOT NEW.run_id
    OR OLD.profile IS NOT NEW.profile
    OR OLD.push_repo IS NOT NEW.push_repo
BEGIN
    UPDATE resource_sample_version SET version = version + 1 WHERE id = 1;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER resource_sample_run_update AFTER UPDATE OF repo_host, repo
    ON runs
WHEN OLD.repo_host IS NOT NEW.repo_host
    OR OLD.repo IS NOT NEW.repo
BEGIN
    UPDATE resource_sample_version SET version = version + 1 WHERE id = 1;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER resource_sample_profile_update AFTER UPDATE OF profile
    ON profile_versions
WHEN OLD.profile IS NOT NEW.profile
BEGIN
    UPDATE resource_sample_version SET version = version + 1 WHERE id = 1;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER resource_sample_node_update AFTER UPDATE OF memory_bytes, reserved_memory_bytes
    ON nodes
WHEN OLD.memory_bytes IS NOT NEW.memory_bytes
    OR OLD.reserved_memory_bytes IS NOT NEW.reserved_memory_bytes
BEGIN
    UPDATE resource_sample_version SET version = version + 1 WHERE id = 1;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER resource_sample_node_insert AFTER INSERT ON nodes
BEGIN
    UPDATE resource_sample_version SET version = version + 1 WHERE id = 1;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER resource_sample_node_delete AFTER DELETE ON nodes
WHEN 1
BEGIN
    UPDATE resource_sample_version SET version = version + 1 WHERE id = 1;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER resource_sample_dispatch_insert;
DROP TRIGGER resource_sample_dispatch_delete;
DROP TRIGGER resource_sample_dispatch_update;
DROP TRIGGER resource_sample_task_update;
DROP TRIGGER resource_sample_run_update;
DROP TRIGGER resource_sample_profile_update;
DROP TRIGGER resource_sample_node_update;
DROP TRIGGER resource_sample_node_insert;
DROP TRIGGER resource_sample_node_delete;
DROP TABLE resource_sample_version;
