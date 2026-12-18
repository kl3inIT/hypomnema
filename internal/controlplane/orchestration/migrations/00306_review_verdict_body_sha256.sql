-- +goose Up
-- The SHA-256 of the CRLF-normalized PR/MR body when the review verdict was recorded (issue #2833).
ALTER TABLE review_verdicts ADD COLUMN body_sha256 TEXT CHECK (body_sha256 IS NULL OR length(body_sha256) = 64);

-- +goose Down
ALTER TABLE review_verdicts DROP COLUMN body_sha256;
