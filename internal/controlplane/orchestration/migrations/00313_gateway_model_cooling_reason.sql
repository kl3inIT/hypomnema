-- +goose Up
-- Why no account serves a model until then, in the provider's words or the gateway's (issue #2895), so a Task that
-- waits for the model says it.
ALTER TABLE gateway_model_cooling ADD COLUMN reason TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE gateway_model_cooling DROP COLUMN reason;
