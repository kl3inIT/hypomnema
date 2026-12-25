-- +goose Up
-- Whether a Bot answered since a moment (BotRepliedSince, asked every 10 seconds) read every message of its chats
-- (issue #2921). Keyed by time first, so a new reply is added at the end of the index. The WHERE is the query's own
-- term: changed in only one place, the index is no longer used.
CREATE INDEX chat_messages_reply ON chat_messages (created_at, chat_id)
WHERE role = 'coordinator';

-- +goose Down
DROP INDEX chat_messages_reply;
