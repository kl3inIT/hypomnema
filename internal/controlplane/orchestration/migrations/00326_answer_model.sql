-- The gateway model that writes a live meeting's suggestions, picked on Meetings → Settings; empty for the default
-- (issue #3006).

-- +goose Up
ALTER TABLE meeting_settings ADD COLUMN answer_model TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE meeting_settings DROP COLUMN answer_model;
