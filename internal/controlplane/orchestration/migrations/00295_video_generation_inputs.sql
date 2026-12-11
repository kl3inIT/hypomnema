-- Seedance's input modes (issue #2570).
--
-- video_generations.ark_model is the model Ark names on the task, which tells what an endpoint id (ep-…) serves, as
-- BeyondPilot#1156 learns it (design decision 4). draft_of is the draft a final is made from, empty for none.
--
-- video_generation_media are the addresses Ark fetches a reference image, video or sound from: the token's SHA-256
-- only, the job and the input's place among its inputs, and when the address stops answering (BeyondPilot#1156,
-- design decision 3). A row is written before the task is made, since Ark may fetch at once, so it names its job by
-- id without a foreign key. Read and written only by package videogen.

-- +goose Up
ALTER TABLE video_generations ADD COLUMN ark_model TEXT NOT NULL DEFAULT '';
ALTER TABLE video_generations ADD COLUMN draft_of TEXT NOT NULL DEFAULT '';

CREATE TABLE video_generation_media (
    token_hash    TEXT    NOT NULL PRIMARY KEY CHECK (length(token_hash) = 64),
    generation_id TEXT    NOT NULL CHECK (length(generation_id) > 0),
    position      INTEGER NOT NULL CHECK (position >= 0),
    expires_at    INTEGER NOT NULL,
    created_at    INTEGER NOT NULL
) STRICT;

CREATE INDEX video_generation_media_generation ON video_generation_media (generation_id);

-- +goose Down
DROP INDEX video_generation_media_generation;
DROP TABLE video_generation_media;
ALTER TABLE video_generations DROP COLUMN draft_of;
ALTER TABLE video_generations DROP COLUMN ark_model;
