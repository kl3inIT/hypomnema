-- The hand-over of a silent node's work (issue #2929).

-- +goose Up
-- How many of a Task's Dispatches the control plane ended early because their node was silent: at NodeSilences the
-- Task fails. Only the owner's reopen resets it.
ALTER TABLE tasks ADD COLUMN node_silences INTEGER NOT NULL DEFAULT 0;

-- UnsettledWork asks for the approvals of each unsettled Dispatch's Run every 30 s: by approvals_status it read every
-- approval ever given, once for each Dispatch.
CREATE INDEX approvals_run ON approvals (run_id) WHERE run_id IS NOT NULL;

-- The other Tasks of the Run whose workers asked for the same request and share its Approval: approvals.task_id names
-- the first one only.
CREATE TABLE approval_tasks (
    task_id     TEXT NOT NULL REFERENCES tasks (id),
    approval_id TEXT NOT NULL REFERENCES approvals (id),
    PRIMARY KEY (task_id, approval_id)
) STRICT, WITHOUT ROWID;

-- +goose Down
DROP TABLE approval_tasks;
DROP INDEX approvals_run;
ALTER TABLE tasks DROP COLUMN node_silences;
