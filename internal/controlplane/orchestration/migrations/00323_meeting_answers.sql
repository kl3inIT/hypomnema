-- The prep note of a meeting recorded live and the suggestions its owner asked for while it ran (issue #3006).

-- +goose Up
-- What the owner wrote for the suggestions to follow, before or during the meeting; empty for none.
ALTER TABLE meetings ADD COLUMN prep_note TEXT NOT NULL DEFAULT '';

-- What the owner is called, for the suggestions' instructions; empty for none.
ALTER TABLE meeting_settings ADD COLUMN user_name TEXT NOT NULL DEFAULT '';

-- A press of a suggestion's button and its answer, deleted with the meeting. An answer is kept when it ends: one that
-- is 'writing' with no control plane writing it was stopped with it. digest is how the request is replayed to the
-- model later; through is the number of the last line the request was sent, so the next one tells the new lines.
CREATE TABLE meeting_answers (
    id         TEXT    NOT NULL PRIMARY KEY,
    meeting_id TEXT    NOT NULL REFERENCES meetings (id) ON DELETE CASCADE,
    action     TEXT    NOT NULL CHECK (action IN ('what_should_i_say')),
    digest     TEXT    NOT NULL,
    through    INTEGER NOT NULL CHECK (through >= 0),
    model      TEXT    NOT NULL,
    state      TEXT    NOT NULL CHECK (state IN ('writing', 'done', 'cut_short', 'failed')),
    text       TEXT    NOT NULL DEFAULT '',
    failure    TEXT    NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL
) STRICT;

CREATE INDEX meeting_answers_meeting ON meeting_answers (meeting_id, created_at);

-- +goose Down
DROP INDEX meeting_answers_meeting;
DROP TABLE meeting_answers;
ALTER TABLE meeting_settings DROP COLUMN user_name;
ALTER TABLE meetings DROP COLUMN prep_note;
