-- Every button of a recorded meeting's thread and the typed question, with whether a picture of the shared tab went
-- with it (issue #3006).

-- +goose Up
-- The table is made again for its wider check. n is the request's number in its meeting, the order the pages keep: two
-- of one millisecond had none. question is what was typed; picture says one was sent, which is all that is kept of it.
CREATE TABLE meeting_answers_new (
    id         TEXT    NOT NULL PRIMARY KEY,
    meeting_id TEXT    NOT NULL REFERENCES meetings (id) ON DELETE CASCADE,
    n          INTEGER NOT NULL CHECK (n > 0),
    action     TEXT    NOT NULL CHECK (action IN
        ('assist', 'what_should_i_say', 'follow_up', 'recap', 'tell_me_more', 'question')),
    question   TEXT    NOT NULL DEFAULT '' CHECK ((action = 'question') = (question <> '')),
    picture    INTEGER NOT NULL DEFAULT 0 CHECK (picture = 0 OR (picture = 1 AND action IN ('assist', 'question'))),
    digest     TEXT    NOT NULL,
    through    INTEGER NOT NULL CHECK (through >= 0),
    model      TEXT    NOT NULL,
    state      TEXT    NOT NULL CHECK (state IN ('writing', 'done', 'cut_short', 'failed')),
    text       TEXT    NOT NULL DEFAULT '',
    failure    TEXT    NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    UNIQUE (meeting_id, n)
) STRICT;

INSERT INTO meeting_answers_new
    (id, meeting_id, n, action, digest, through, model, state, text, failure, created_at)
SELECT id, meeting_id, row_number() OVER (PARTITION BY meeting_id ORDER BY created_at, rowid), action, digest, through,
       model, state, text, failure, created_at
FROM meeting_answers;

DROP INDEX meeting_answers_meeting;
DROP TABLE meeting_answers;
ALTER TABLE meeting_answers_new RENAME TO meeting_answers;

-- +goose Down
CREATE TABLE meeting_answers_old (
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

INSERT INTO meeting_answers_old (id, meeting_id, action, digest, through, model, state, text, failure, created_at)
SELECT id, meeting_id, action, digest, through, model, state, text, failure, created_at
FROM meeting_answers WHERE action = 'what_should_i_say' ORDER BY meeting_id, n;

DROP TABLE meeting_answers;
ALTER TABLE meeting_answers_old RENAME TO meeting_answers;
CREATE INDEX meeting_answers_meeting ON meeting_answers (meeting_id, created_at);
