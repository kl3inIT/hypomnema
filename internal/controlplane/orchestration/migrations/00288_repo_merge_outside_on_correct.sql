-- Per-repository switch for turning the host's auto-merge on for a pull request no worker made once the review of its
-- current head is correct (issue #2510). Off by default.

-- +goose Up
ALTER TABLE repos ADD COLUMN merge_outside_on_correct INTEGER NOT NULL DEFAULT 0
    CHECK (merge_outside_on_correct IN (0, 1));

-- +goose Down
ALTER TABLE repos DROP COLUMN merge_outside_on_correct;
