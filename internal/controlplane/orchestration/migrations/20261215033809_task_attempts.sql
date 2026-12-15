-- How many Dispatches of a Task ended failed or abandoned in a row (issue #2766): at MaxTaskAttempts the Task fails,
-- as OmniRoute ends a request after maxGlobalAttempts tries across its targets and fallbacks. Reset with
-- failure_count when the Task is reopened or followed up.

-- +goose Up
ALTER TABLE tasks ADD COLUMN attempts INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE tasks DROP COLUMN attempts;
