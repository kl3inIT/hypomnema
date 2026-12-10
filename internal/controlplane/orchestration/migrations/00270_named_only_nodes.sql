-- A node that takes only work that names it (issue #2297), and the node a Task names. named_only is the owner's
-- setting, off by default; a Task's node_id is NULL for a Task that names no node, which runs on any node that is not
-- named_only. It is checked when the Task is created; a node is never removed from nodes, only marked deleted, and
-- no foreign key is declared so that Down can drop the column.

-- +goose Up
ALTER TABLE nodes ADD COLUMN named_only INTEGER NOT NULL DEFAULT 0 CHECK (named_only IN (0, 1));
ALTER TABLE tasks ADD COLUMN node_id TEXT;

-- +goose Down
ALTER TABLE tasks DROP COLUMN node_id;
ALTER TABLE nodes DROP COLUMN named_only;
