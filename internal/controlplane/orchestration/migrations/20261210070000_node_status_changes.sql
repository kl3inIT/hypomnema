-- Every change of a node's status (drain, resume, removal), with who made it and why (issue #2557), as Kubernetes
-- records the actor of a cordon and Coder keeps an audit log row for each change.
-- actor_kind: user (a web session), key (an owner's API token), bot (a Bot's token), server (the server's own
-- `hypomnema nodes` command). actor names it: the user's or token's id, the Bot's id, or the command.

-- +goose Up
CREATE TABLE node_status_changes (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    node_id     TEXT    NOT NULL REFERENCES nodes (id),
    from_status TEXT    NOT NULL,
    status      TEXT    NOT NULL CHECK (status IN ('active', 'drained', 'deleted')),
    actor_kind  TEXT    NOT NULL CHECK (actor_kind IN ('user', 'key', 'bot', 'server')),
    actor       TEXT    NOT NULL,
    actor_name  TEXT    NOT NULL DEFAULT '',
    reason      TEXT    NOT NULL DEFAULT '',
    created_at  INTEGER NOT NULL
) STRICT;

CREATE INDEX node_status_changes_node ON node_status_changes (node_id, id);

-- +goose Down
DROP INDEX node_status_changes_node;
DROP TABLE node_status_changes;
