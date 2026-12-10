-- A review of a pull request from a fork runs none of its code (issue #2262): its Task is read-only, and its worker
-- gets no shell that writes or reaches the network, and a read-only token. As ClawSweeper's review sandbox: read-only
-- filesystem and a read-only one-repository token (docs/pr-review-comments.md, "Reviewer network boundary").

-- +goose Up
ALTER TABLE tasks ADD COLUMN read_only INTEGER NOT NULL DEFAULT 0 CHECK (read_only IN (0, 1));

-- +goose Down
ALTER TABLE tasks DROP COLUMN read_only;
