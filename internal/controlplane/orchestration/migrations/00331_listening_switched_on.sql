-- listening_sources.switched_on says the owner himself switched the source on, with its notice shown (issue #3058): a
-- signed-in source (X, LinkedIn, TikTok) may then be read through treg without its account's consent card, which
-- consented_at still holds and its account still needs. off = 0 does not say it: a reading, an error or an order
-- writes the row too. The default keeps every source as it is.

-- +goose Up
ALTER TABLE listening_sources ADD COLUMN switched_on INTEGER NOT NULL DEFAULT 0 CHECK (switched_on IN (0, 1));

-- +goose Down
ALTER TABLE listening_sources DROP COLUMN switched_on;
