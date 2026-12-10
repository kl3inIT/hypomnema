-- Measurement aid for Bot prompt prefix rewrites within a tool loop (issue #2549, audit finding 3).
-- prefix_diverged_at: 0-based index of the first message whose hash differed from the previous Claude chat request on
-- the same key and account within the hour; NULL when there was no prior request or the shared prefix was identical.
-- prompt_messages: number of messages in that Claude chat request; NULL for non-Claude-chat rows and rows before this
-- migration.

-- +goose Up
ALTER TABLE gateway_usage ADD COLUMN prefix_diverged_at INTEGER;
ALTER TABLE gateway_usage ADD COLUMN prompt_messages INTEGER;

-- +goose Down
ALTER TABLE gateway_usage DROP COLUMN prompt_messages;
ALTER TABLE gateway_usage DROP COLUMN prefix_diverged_at;
