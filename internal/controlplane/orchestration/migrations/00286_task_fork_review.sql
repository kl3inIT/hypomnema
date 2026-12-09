-- A review of a pull request from a fork (issue #2477, rows 3 and 6) receives the read-only App token as GH_TOKEN
-- in its process environment on both public and private repositories, while read_only (the deny list and edit-tool
-- restrictions) applies only on public repositories.

-- +goose Up
ALTER TABLE tasks ADD COLUMN fork_review INTEGER NOT NULL DEFAULT 0 CHECK (fork_review IN (0, 1));

-- +goose Down
ALTER TABLE tasks DROP COLUMN fork_review;
