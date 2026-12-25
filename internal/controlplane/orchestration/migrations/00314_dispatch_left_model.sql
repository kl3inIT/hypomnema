-- +goose Up
-- The model a Task names and this Dispatch does not run on, and why, in the provider's words (issue #2895); empty for
-- a Dispatch on the Task's own model and for a Task that names none.
ALTER TABLE dispatches ADD COLUMN left_model TEXT NOT NULL DEFAULT '';
ALTER TABLE dispatches ADD COLUMN left_reason TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE dispatches DROP COLUMN left_reason;
ALTER TABLE dispatches DROP COLUMN left_model;
