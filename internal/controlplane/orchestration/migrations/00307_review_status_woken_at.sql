-- +goose Up
-- A correct verdict's coordinator wake waits until its review status is posted or fails to post (issue #2837).
-- Existing rows were already woken when their verdict's task.status event was emitted.
ALTER TABLE review_statuses ADD COLUMN woken_at INTEGER;
UPDATE review_statuses SET woken_at = queued_at;

-- +goose Down
ALTER TABLE review_statuses DROP COLUMN woken_at;
