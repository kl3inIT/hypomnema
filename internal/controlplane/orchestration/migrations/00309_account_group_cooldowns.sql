-- +goose Up
-- Per-quota-group cooldowns for runtimes whose models share separate quota buckets (Antigravity's
-- gemini vs 3p buckets, issue #2866; learned from modelgateway/antigravity_quota_group.go).
CREATE TABLE account_group_cooldowns (
    runtime     TEXT    NOT NULL,
    account_ref TEXT    NOT NULL,
    quota_group TEXT    NOT NULL,
    until       INTEGER NOT NULL,
    code        TEXT    NOT NULL,
    reason      TEXT    NOT NULL,
    PRIMARY KEY (runtime, account_ref, quota_group)
) STRICT, WITHOUT ROWID;

-- +goose Down
DROP TABLE account_group_cooldowns;
