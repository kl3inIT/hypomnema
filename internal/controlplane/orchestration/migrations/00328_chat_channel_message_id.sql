-- A message written from a Channel keeps its id at the service, as Hermes keeps platform_message_id on its
-- transcript rows (hermes_state.py), so the Channel tells which of the messages it waits on pi was given (issue #2951).

-- +goose Up
ALTER TABLE chat_messages ADD COLUMN channel_message_id TEXT;
ALTER TABLE chat_queue ADD COLUMN channel_message_id TEXT;
CREATE INDEX chat_messages_channel_message ON chat_messages (chat_id, channel_message_id)
WHERE channel_message_id IS NOT NULL;

-- +goose Down
DROP INDEX chat_messages_channel_message;
ALTER TABLE chat_queue DROP COLUMN channel_message_id;
ALTER TABLE chat_messages DROP COLUMN channel_message_id;
