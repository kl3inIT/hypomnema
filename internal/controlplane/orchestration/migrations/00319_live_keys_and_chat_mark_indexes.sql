-- +goose Up
-- Indexes for two reads that went through far more rows than they return (issue #2921). Each WHERE is made of the
-- query's own terms: a term changed in only one place stops the index being used.

-- ListDispatchesWithGatewayKeys runs at nearly every wake; keys are revoked and kept, so few are live.
CREATE INDEX gateway_keys_live_dispatch ON gateway_keys (dispatch_id)
WHERE dispatch_id IS NOT NULL AND revoked_at IS NULL;

-- The routine and channel marks of ListChats and GetChatMarks. typeof(event_seq) = 'null' means event_seq IS NULL
-- and keeps SQLite from preferring the UNIQUE (chat_id, event_seq) index over this one (as in 00237).
CREATE INDEX chat_messages_routine_wake ON chat_messages (chat_id)
WHERE kind = 'wake' AND typeof(event_seq) = 'null' AND to_coordinator = 1 AND text LIKE 'Routine %';

CREATE INDEX chat_messages_sender ON chat_messages (chat_id)
WHERE role = 'owner' AND sender_id IS NOT NULL;

-- +goose Down
DROP INDEX chat_messages_sender;
DROP INDEX chat_messages_routine_wake;
DROP INDEX gateway_keys_live_dispatch;
