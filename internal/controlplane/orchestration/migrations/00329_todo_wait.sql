-- A Bot that waits for the owner's word (issue #3023, row 10): wait marks the to-do it added for it, as JSON
-- {"key", "holds", "chat"}: the Bot's name for the thing waited for, the pull requests held for it and the chat the
-- Bot waits in. NULL for every other to-do.

-- +goose Up
ALTER TABLE todos ADD COLUMN wait TEXT CHECK (wait IS NULL OR json_valid(wait));
CREATE INDEX todos_wait ON todos (state) WHERE wait IS NOT NULL;

-- +goose Down
DROP INDEX todos_wait;
ALTER TABLE todos DROP COLUMN wait;
