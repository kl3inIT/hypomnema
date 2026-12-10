-- A fix round for a contributor-fork pull request starts from and pushes to the fork's repository rather than the
-- Run's own repository (issue #2278, case 4). NULL when the Task works on the Run's repository.

-- +goose Up
ALTER TABLE tasks ADD COLUMN push_repo TEXT;

-- +goose Down
ALTER TABLE tasks DROP COLUMN push_repo;
