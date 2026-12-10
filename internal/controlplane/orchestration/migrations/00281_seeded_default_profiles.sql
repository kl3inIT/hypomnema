-- Default profiles (deploy/profiles/*.yaml) are seeded at most once per deployment (issue #2438). Keeping the
-- mark apart from profiles ensures a hard-deleted unused profile (DeleteProfile removes its row completely) is not
-- recreated on the next start.

-- +goose Up
CREATE TABLE seeded_default_profiles (
    name      TEXT    NOT NULL PRIMARY KEY,
    seeded_at INTEGER NOT NULL
) STRICT;

-- +goose Down
DROP TABLE seeded_default_profiles;
