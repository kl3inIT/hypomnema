-- +goose Up
-- When the clean-up found that a Dispatch settled long ago has no transcript item left (issue #2921). A pass reads only
-- the Dispatches without it, so its cost does not grow with the history (Gitea's action_task.log_expired).
ALTER TABLE dispatches ADD COLUMN items_dropped_at INTEGER;

CREATE INDEX dispatches_items_kept ON dispatches (settled_at, id)
    WHERE settled_at IS NOT NULL AND items_dropped_at IS NULL;

-- A Dispatch takes items at any status and time, from its node and from a rewind: one that comes after the mark makes
-- the Dispatch due again, whoever writes it.
-- +goose StatementBegin
CREATE TRIGGER dispatch_items_undo_dropped AFTER INSERT ON dispatch_items
BEGIN
    UPDATE dispatches SET items_dropped_at = NULL WHERE id = NEW.dispatch_id AND items_dropped_at IS NOT NULL;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER dispatch_items_undo_dropped;
DROP INDEX dispatches_items_kept;
ALTER TABLE dispatches DROP COLUMN items_dropped_at;
