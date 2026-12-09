-- The line an ask leaves in the asked Bot's main chat for the owner (issue #2454): notice_seq is that line's seq, NULL
-- when the Bot had no main chat. (to_bot, notice_seq) finds the asks a chat shows a notice of.

-- +goose Up
ALTER TABLE bot_asks ADD COLUMN notice_seq INTEGER;
CREATE INDEX bot_asks_to_bot ON bot_asks (to_bot, notice_seq);

-- +goose Down
DROP INDEX bot_asks_to_bot;
ALTER TABLE bot_asks DROP COLUMN notice_seq;
