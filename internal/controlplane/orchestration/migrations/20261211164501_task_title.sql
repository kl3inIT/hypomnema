-- A Task's short title, which the coordinator gives it for the owner's chat (issue #2631); NULL for a Task made
-- without one, which the web client names by its spec's first line.

-- +goose Up
ALTER TABLE tasks ADD COLUMN title TEXT;

-- +goose Down
ALTER TABLE tasks DROP COLUMN title;
