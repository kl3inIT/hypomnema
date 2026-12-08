-- The providers the owner marks free (issue #2405), such as a self-hosted or internal endpoint: every model one serves
-- costs 0 unless the model sets its own price. Kept apart from the provider's row and YAML, as hidden_models is: a
-- provider's YAML is written again whenever its vendor's list is read, and its row is read at older schemas by
-- code that does not know the mark. A provider removed takes its mark with it.

-- +goose Up
CREATE TABLE free_providers (
    provider TEXT NOT NULL PRIMARY KEY REFERENCES providers (name) ON DELETE CASCADE
) STRICT;

-- +goose Down
DROP TABLE free_providers;
