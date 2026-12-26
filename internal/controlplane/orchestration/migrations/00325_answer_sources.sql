-- What an answer in a meeting may read besides the call (issue #3006, item 5): passages of the main Bot's notes and of
-- past meetings, as Project Raven keeps the chunks of its files and of its sessions
-- (src/main/services/ragService.ts, sessionIndexService.ts), found by words over FTS5 as the chats are
-- (00176_chat_search.sql, 00177_chat_search_folds_diacritics.sql) and not by an embedding.

-- +goose Up
-- What the owner left out of a meeting's answers (meetingstore.LeftOut), a JSON object; {} leaves nothing out.
ALTER TABLE meetings ADD COLUMN left_out TEXT NOT NULL DEFAULT '{}';

-- A passage is of a meeting or of a note. A change of its source only marks it stale here, so that writing a meeting's
-- notes never touches the index; meetingstore.IndexPassages writes the passages of a source again that has none or
-- stale ones, before the next search. They are deleted with their source. A source without a word has one, empty.
CREATE TABLE answer_passages (
    id         INTEGER PRIMARY KEY,
    meeting_id TEXT REFERENCES meetings (id) ON DELETE CASCADE,
    note_bot   TEXT,
    note_path  TEXT,
    text       TEXT NOT NULL,
    stale      INTEGER NOT NULL DEFAULT 0 CHECK (stale IN (0, 1)),
    CHECK ((meeting_id IS NULL) = (note_path IS NOT NULL) AND (note_bot IS NULL) = (note_path IS NULL))
) STRICT;
CREATE INDEX answer_passages_meeting ON answer_passages (meeting_id) WHERE meeting_id IS NOT NULL;
CREATE INDEX answer_passages_note ON answer_passages (note_bot, note_path) WHERE note_path IS NOT NULL;

CREATE VIRTUAL TABLE answer_passages_fts USING fts5(
    text, content = 'answer_passages', content_rowid = 'id', tokenize = 'unicode61 remove_diacritics 2'
);

-- The index reads its text from the table (sqlite.org/fts5.html, "External Content Tables", and its triggers). A
-- passage's text is never changed, only deleted.
-- +goose StatementBegin
CREATE TRIGGER answer_passages_insert AFTER INSERT ON answer_passages BEGIN
    INSERT INTO answer_passages_fts (rowid, text) VALUES (new.id, new.text);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER answer_passages_delete AFTER DELETE ON answer_passages BEGIN
    INSERT INTO answer_passages_fts (answer_passages_fts, rowid, text) VALUES ('delete', old.id, old.text);
END;
-- +goose StatementEnd

-- A line, its translation, a new voice and who hears a meeting are written while it records: no trigger is on them
-- (issue #2972). A meeting has no passages before it has ended, and none of its lines is added after.
-- +goose StatementBegin
CREATE TRIGGER answer_passages_line_update AFTER UPDATE OF text, speaker ON meeting_lines BEGIN
    UPDATE answer_passages SET stale = 1 WHERE meeting_id = new.meeting_id;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER answer_passages_line_delete AFTER DELETE ON meeting_lines BEGIN
    UPDATE answer_passages SET stale = 1 WHERE meeting_id = old.meeting_id;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER answer_passages_speaker_update AFTER UPDATE OF name ON meeting_speakers BEGIN
    UPDATE answer_passages SET stale = 1 WHERE meeting_id = new.meeting_id;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER answer_passages_notes_update AFTER UPDATE OF summary, sections ON meeting_notes BEGIN
    UPDATE answer_passages SET stale = 1 WHERE meeting_id = new.meeting_id;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER answer_passages_item_insert AFTER INSERT ON meeting_items BEGIN
    UPDATE answer_passages SET stale = 1 WHERE meeting_id = new.meeting_id;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER answer_passages_item_update AFTER UPDATE OF kind, text, owner, owner_track, owner_speaker, due
ON meeting_items BEGIN
    UPDATE answer_passages SET stale = 1 WHERE meeting_id = new.meeting_id;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER answer_passages_item_delete AFTER DELETE ON meeting_items BEGIN
    UPDATE answer_passages SET stale = 1 WHERE meeting_id = old.meeting_id;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER answer_passages_note_update AFTER UPDATE ON memory_notes BEGIN
    UPDATE answer_passages SET stale = 1
    WHERE note_bot = old.name AND note_path = old.path AND old.kind = 'bot';
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER answer_passages_note_delete AFTER DELETE ON memory_notes BEGIN
    DELETE FROM answer_passages WHERE note_bot = old.name AND note_path = old.path AND old.kind = 'bot';
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER answer_passages_note_delete;
DROP TRIGGER answer_passages_note_update;
DROP TRIGGER answer_passages_item_delete;
DROP TRIGGER answer_passages_item_update;
DROP TRIGGER answer_passages_item_insert;
DROP TRIGGER answer_passages_notes_update;
DROP TRIGGER answer_passages_speaker_update;
DROP TRIGGER answer_passages_line_delete;
DROP TRIGGER answer_passages_line_update;
DROP TABLE answer_passages;
DROP TABLE answer_passages_fts;
ALTER TABLE meetings DROP COLUMN left_out;
