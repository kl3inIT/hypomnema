-- +goose Up
-- The account each conversation of a subscription runtime was last served on, by its session or by the digest of
-- its prefix, so a restart keeps a warm conversation on its account (issue #2547). Only digests, never a prompt.
CREATE TABLE subscription_pins (
    runtime    TEXT    NOT NULL,
    kind       TEXT    NOT NULL CHECK (kind IN ('session', 'prefix')),
    pin_key    TEXT    NOT NULL,
    account_id TEXT    NOT NULL,
    used_at    INTEGER NOT NULL,
    PRIMARY KEY (runtime, kind, pin_key)
) STRICT, WITHOUT ROWID;

CREATE INDEX subscription_pins_age ON subscription_pins(kind, used_at);

-- +goose Down
DROP TABLE subscription_pins;
