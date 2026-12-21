-- +goose Up
-- A Channel whose connection the service ended for good (issue #2880): the loss is stored so its hold survives a
-- restart and the owner is told once per loss id, however often the Channel retries, is edited or the control
-- plane restarts.
CREATE TABLE channel_losses (
    channel     TEXT    NOT NULL PRIMARY KEY REFERENCES channels (name) ON DELETE CASCADE,
    device      TEXT    NOT NULL,
    kind        TEXT    NOT NULL,
    reason      TEXT    NOT NULL,
    action      TEXT    NOT NULL,
    loss_id     TEXT    NOT NULL,
    expires_at  INTEGER,
    notice_done INTEGER NOT NULL DEFAULT 0,
    created_at  INTEGER NOT NULL
) STRICT, WITHOUT ROWID;

-- +goose Down
DROP TABLE channel_losses;
