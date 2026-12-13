-- The OpenRouter providers the owner lets serve paid models (issue #2684). An OpenRouter provider serves only the
-- models OpenRouter's catalog says are free unless it is here, so the option is on by default. Kept apart from the
-- provider's row and YAML, as free_providers is: a provider's YAML is written again whenever its vendor's list is
-- read. A provider removed takes its mark with it.

-- +goose Up
CREATE TABLE paid_model_providers (
    provider TEXT NOT NULL PRIMARY KEY REFERENCES providers (name) ON DELETE CASCADE
) STRICT;

-- +goose Down
DROP TABLE paid_model_providers;
