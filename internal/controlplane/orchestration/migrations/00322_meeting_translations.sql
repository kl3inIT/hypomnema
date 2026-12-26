-- A translation under each line of a meeting recorded live (issue #3006).

-- +goose Up
-- The language the owner reads each line in beside its own words, chosen when the meeting starts and kept for a
-- resumed recording; empty for none.
ALTER TABLE meetings ADD COLUMN translate_to TEXT NOT NULL DEFAULT '';

-- The line's translation, only shown: the notes and everything else read text.
ALTER TABLE meeting_lines ADD COLUMN translation TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE meeting_lines DROP COLUMN translation;
ALTER TABLE meetings DROP COLUMN translate_to;
