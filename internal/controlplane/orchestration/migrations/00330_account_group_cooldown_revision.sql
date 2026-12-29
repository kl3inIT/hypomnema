-- +goose Up
ALTER TABLE account_group_cooldowns ADD COLUMN revision INTEGER NOT NULL DEFAULT 1;

-- +goose Down
ALTER TABLE account_group_cooldowns DROP COLUMN revision;
