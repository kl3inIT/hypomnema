-- +goose Up
-- The SHA-256 of the pull request's body a reviewer had to read (issue #2848). review_heads keeps the body the newest
-- read of the host saw beside its head; a reviewer's Dispatch that starts copies it, and the verdict takes it. The row
-- is kept from the first Dispatch since the last verdict, NULL when no read had seen the body.
ALTER TABLE review_heads ADD COLUMN body_sha256 TEXT CHECK (body_sha256 IS NULL OR length(body_sha256) = 64);

CREATE TABLE review_body_snapshots (
    task_id     TEXT NOT NULL PRIMARY KEY REFERENCES tasks (id),
    body_sha256 TEXT CHECK (body_sha256 IS NULL OR length(body_sha256) = 64)
) STRICT;

-- +goose Down
DROP TABLE review_body_snapshots;
ALTER TABLE review_heads DROP COLUMN body_sha256;
