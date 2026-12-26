-- name: InsertMeeting :exec
-- The words to hear right are the shared list's since issue #747; the meeting's own terms are left empty.
INSERT INTO meetings (id, title, titled, language, people, file_name, media_type, size, state, created_at, updated_at)
VALUES (@id, @title, @titled, @language, @people, @file_name, @media_type, @size, 'transcribing', @now, @now);

-- name: InsertLiveMeeting :execrows
-- A meeting recorded live (issue #820), only while no other is recording: one at a time, so at most two streams.
INSERT INTO meetings (id, title, titled, language, people, file_name, media_type, size, state, source, kind,
                      translate_to, prep_note, left_out, created_at, updated_at)
SELECT @id, @title, @titled, @language, @people, 'recording.wav', 'audio/wav', 0, 'recording', 'live', @kind,
       @translate_to, @prep_note, @left_out, @now, @now
WHERE NOT EXISTS (SELECT 1 FROM meetings WHERE state = 'recording');

-- name: MeetingRecording :many
SELECT id FROM meetings WHERE state = 'recording' ORDER BY created_at, id;

-- name: EndLiveMeeting :execrows
-- A live meeting ends once: only from recording, and never through transcribing, which the work would hear again.
-- Who heard it is the provider a stream last opened on (HeardLiveMeeting), else the one given.
UPDATE meetings SET state = 'transcribed', size = @size, duration_ms = @duration_ms,
    provider = CASE WHEN provider = '' THEN @provider ELSE provider END,
    model = CASE WHEN provider = '' THEN @model ELSE model END, updated_at = @now
WHERE id = @id AND state = 'recording';

-- name: HeardLiveMeeting :exec
-- The provider and model a track of a meeting being recorded streams to, each time a stream opens (issue #1732).
UPDATE meetings SET provider = @provider, model = @model WHERE id = @id AND state = 'recording';

-- name: StartLiveNotes :exec
UPDATE meeting_notes SET state = 'writing', updated_at = @now WHERE meeting_id = @meeting_id AND state = 'waiting';

-- name: LastMeetingLine :one
-- The number the next line takes, and where a track's last line ends.
SELECT CAST(coalesce(max(n), 0) AS INTEGER) AS n,
       CAST(coalesce(max(CASE WHEN track = @track THEN end_ms END), -1) AS INTEGER) AS track_end_ms
FROM meeting_lines WHERE meeting_id = @meeting_id;

-- name: InsertMeetingNotes :exec
-- The notes are sectioned by the meeting's topics since issue #771; the format column keeps 'auto'.
INSERT INTO meeting_notes (meeting_id, format, state, updated_at) VALUES (@meeting_id, 'auto', 'waiting', @now);

-- name: GetMeeting :one
SELECT * FROM meetings WHERE id = @id;

-- name: GetMeetingNotes :one
SELECT * FROM meeting_notes WHERE meeting_id = @meeting_id;

-- name: ListMeetings :many
-- The newest first; with a query, those whose title or a line holds it.
SELECT m.*, n.state AS notes_state, n.summary AS notes_summary, n.written_at AS notes_written_at,
       (SELECT count(*) FROM meeting_items i WHERE i.meeting_id = m.id AND i.kind = 'action') AS actions,
       (SELECT count(*) FROM meeting_items i WHERE i.meeting_id = m.id AND i.kind = 'action' AND i.done = 0)
           AS open_actions
FROM meetings m
JOIN meeting_notes n ON n.meeting_id = m.id
WHERE CAST(@query AS TEXT) = ''
   OR m.title LIKE '%' || @query || '%'
   OR EXISTS (SELECT 1 FROM meeting_lines l WHERE l.meeting_id = m.id AND l.text LIKE '%' || @query || '%')
ORDER BY m.created_at DESC, m.id DESC
LIMIT @lim;

-- name: ListMeetingSpeakers :many
SELECT * FROM meeting_speakers WHERE meeting_id = @meeting_id ORDER BY track, position, label;

-- name: ListSpeakersOfMeetings :many
-- The voices of every meeting listed, for their cards.
SELECT s.meeting_id, s.track, s.label, s.position, s.name, m.kind AS meeting_kind,
       CAST(coalesce((SELECT sum(l.end_ms - l.start_ms) FROM meeting_lines l
                      WHERE l.meeting_id = s.meeting_id AND l.track = s.track AND l.speaker = s.label), 0)
            AS INTEGER) AS talk_ms
FROM meeting_speakers s
JOIN meetings m ON m.id = s.meeting_id
WHERE s.meeting_id IN (sqlc.slice('ids'))
ORDER BY s.meeting_id, CASE s.track WHEN 'mic' THEN 0 ELSE 1 END, s.track, s.position, s.label;

-- name: ListMeetingLines :many
-- By when they were said: the tracks of a live meeting append their lines out of n's order (issue #820).
SELECT * FROM meeting_lines WHERE meeting_id = @meeting_id ORDER BY start_ms, n;

-- name: GetMeetingLine :one
SELECT * FROM meeting_lines WHERE meeting_id = @meeting_id AND n = @n;

-- name: ListMeetingItems :many
SELECT * FROM meeting_items WHERE meeting_id = @meeting_id ORDER BY kind, position;

-- name: GetMeetingItem :one
SELECT * FROM meeting_items WHERE id = @id;

-- name: ListMeetingActions :many
-- Every action of every meeting, the newest meeting first, with its meeting's title and the name of its voice.
SELECT i.*, m.title AS meeting_title, m.created_at AS meeting_created_at, m.kind AS meeting_kind,
       s.name AS speaker_name,
       s.position AS speaker_position
FROM meeting_items i
JOIN meetings m ON m.id = i.meeting_id
LEFT JOIN meeting_speakers s
    ON s.meeting_id = i.meeting_id AND s.track = i.owner_track AND s.label = i.owner_speaker
WHERE i.kind = 'action'
ORDER BY m.created_at DESC, m.id, i.position;

-- name: ClaimMeetingTranscription :execrows
-- A transcription is taken up: counted, so that one the control plane keeps stopping in ends.
UPDATE meetings SET attempts = attempts + 1, updated_at = @now WHERE id = @id AND state = 'transcribing';

-- name: MeetingsTranscribing :many
SELECT id FROM meetings WHERE state = 'transcribing' ORDER BY created_at, id;

-- name: NotesWriting :many
SELECT n.meeting_id FROM meeting_notes n JOIN meetings m ON m.id = n.meeting_id
WHERE n.state = 'writing' AND m.state = 'transcribed'
ORDER BY n.updated_at, n.meeting_id;

-- name: FailMeeting :exec
UPDATE meetings SET state = 'failed', failure = @failure, updated_at = @now WHERE id = @id;

-- name: TranscribedMeeting :exec
UPDATE meetings SET state = 'transcribed', failure = '', duration_ms = @duration_ms, provider = @provider,
    model = @model, language = CASE WHEN language = '' THEN @language ELSE language END, updated_at = @now
WHERE id = @id;

-- name: InsertMeetingSpeaker :exec
INSERT INTO meeting_speakers (meeting_id, track, label, position, name)
VALUES (@meeting_id, @track, @label, @position, @name);

-- name: InsertMeetingLine :exec
INSERT INTO meeting_lines (meeting_id, n, track, start_ms, end_ms, speaker, heard, text)
VALUES (@meeting_id, @n, @track, @start_ms, @end_ms, @speaker, @heard, @text);

-- name: TranslateMeetingLine :exec
-- Apart from the line's insert, so that a translation refused never costs the line (issue #3006).
UPDATE meeting_lines SET translation = @translation WHERE meeting_id = @meeting_id AND n = @n;

-- name: DeleteMeetingTranscript :exec
DELETE FROM meeting_lines WHERE meeting_id = @meeting_id;

-- name: DeleteMeetingSpeakers :exec
DELETE FROM meeting_speakers WHERE meeting_id = @meeting_id;

-- name: SetNotesState :exec
UPDATE meeting_notes SET state = @state, failure = @failure, updated_at = @now WHERE meeting_id = @meeting_id;

-- name: WriteNotesAgain :execrows
-- The owner asks for the notes again; not while they are being written or the transcript is not there.
UPDATE meeting_notes SET state = 'writing', failure = '', attempts = 0, updated_at = @now
WHERE meeting_id = @meeting_id AND state IN ('ready', 'failed');

-- name: ClaimNotes :execrows
UPDATE meeting_notes SET attempts = attempts + 1, updated_at = @now WHERE meeting_id = @meeting_id AND state = 'writing';

-- name: SaveNotes :exec
UPDATE meeting_notes SET state = 'ready', failure = '', model = @model, summary = @summary, sections = @sections,
    written_at = @now, updated_at = @now
WHERE meeting_id = @meeting_id;

-- name: SetWrittenTitle :exec
-- The title the notes wrote, for a meeting the owner did not title.
UPDATE meetings SET title = @title, updated_at = @now WHERE id = @id AND titled = 0;

-- name: DeleteMeetingItems :exec
DELETE FROM meeting_items WHERE meeting_id = @meeting_id;

-- name: InsertMeetingItem :exec
INSERT INTO meeting_items (id, meeting_id, kind, position, text, owner, owner_track, owner_speaker, due, quote, line,
                           start_ms)
VALUES (@id, @meeting_id, @kind, @position, @text, @owner, @owner_track, @owner_speaker, @due, @quote, @line,
        @start_ms);

-- name: SetMeetingItemDone :execrows
UPDATE meeting_items SET done = @done WHERE id = @id AND kind = 'action';

-- name: NameMeetingSpeaker :exec
UPDATE meeting_speakers SET name = @name WHERE meeting_id = @meeting_id AND track = @track AND label = @label;

-- name: MoveMeetingLines :exec
-- Every line of one voice is shown as another's of its track.
UPDATE meeting_lines SET speaker = @to_label
WHERE meeting_id = @meeting_id AND track = @track AND speaker = @from_label;

-- name: MoveMeetingLine :exec
UPDATE meeting_lines SET speaker = @speaker WHERE meeting_id = @meeting_id AND n = @n;

-- name: MoveMeetingItemOwners :exec
UPDATE meeting_items SET owner_speaker = @to_label
WHERE meeting_id = @meeting_id AND owner_track = @track AND owner_speaker = @from_label;

-- name: DeleteSilentSpeakers :exec
-- Voices left with no line and owning no action, after a line or a voice was given to another.
DELETE FROM meeting_speakers
WHERE meeting_speakers.meeting_id = @meeting_id
  AND NOT EXISTS (SELECT 1 FROM meeting_lines l
                  WHERE l.meeting_id = meeting_speakers.meeting_id AND l.track = meeting_speakers.track
                    AND l.speaker = meeting_speakers.label)
  AND NOT EXISTS (SELECT 1 FROM meeting_items i
                  WHERE i.meeting_id = meeting_speakers.meeting_id AND i.owner_track = meeting_speakers.track
                    AND i.owner_speaker = meeting_speakers.label);

-- name: DeleteMeeting :execrows
DELETE FROM meetings WHERE id = @id;

-- name: GetMeetingSettings :one
SELECT * FROM meeting_settings WHERE id = 1;

-- name: SetMeetingSettings :exec
INSERT INTO meeting_settings (id, notes_model, answer_model, user_name, updated_at)
VALUES (1, @notes_model, @answer_model, @user_name, @now)
ON CONFLICT (id) DO UPDATE SET notes_model = excluded.notes_model, answer_model = excluded.answer_model,
                               user_name = excluded.user_name, updated_at = excluded.updated_at;

-- name: SetMeetingLineText :execrows
-- The owner's fix of what a line says (issue #747).
UPDATE meeting_lines SET text = @text WHERE meeting_id = @meeting_id AND n = @n;

-- name: ListMeetingWords :many
-- The owner's words to hear right, in the order they were added (issue #747); rowid orders the words added in one
-- millisecond, as SQLite gives a new row the largest rowid yet plus one (issue #758).
SELECT word FROM meeting_words ORDER BY created_at, rowid;

-- name: InsertMeetingWord :exec
INSERT OR IGNORE INTO meeting_words (word, created_at) VALUES (@word, @now);

-- name: DeleteMeetingWord :exec
DELETE FROM meeting_words WHERE word = @word;

-- name: MeetingSpeakerNames :many
-- The names the owner gave voices, the most recently heard first: words to hear right in the next meetings, as
-- Nojoin's people library carries names across recordings.
SELECT CAST(s.name AS TEXT) AS name FROM meeting_speakers s JOIN meetings m ON m.id = s.meeting_id
WHERE s.name IS NOT NULL
GROUP BY s.name
ORDER BY max(m.created_at) DESC, s.name;

-- name: MeetingBotNames :many
-- The Bots' names, read as words to hear right; the bots table is the Bots' own.
SELECT name FROM bots ORDER BY position, created_at, name;

-- name: MeetingRepoNames :many
-- The registered repositories' names, read as words to hear right; the repos table is the Runs' own.
SELECT name FROM repos ORDER BY created_at, name;

-- name: SetMeetingPrepNote :execrows
UPDATE meetings SET prep_note = @prep_note, updated_at = @now WHERE id = @id;

-- name: InsertMeetingAnswer :one
-- Only while the meeting is being recorded (issue #3006); it takes the meeting's next number.
INSERT INTO meeting_answers (id, meeting_id, n, action, question, picture, digest, through, model, state, created_at)
SELECT @id, m.id, (SELECT coalesce(max(a.n), 0) + 1 FROM meeting_answers a WHERE a.meeting_id = m.id), @action,
       @question, @picture, @digest, @through, @model, 'writing', @now
FROM meetings m WHERE m.id = @meeting_id AND m.state = 'recording'
RETURNING n;

-- name: SetMeetingAnswerPictured :exec
UPDATE meeting_answers SET picture = @picture WHERE id = @id AND state = 'writing';

-- name: EndMeetingAnswer :exec
UPDATE meeting_answers SET state = @state, text = @text, failure = @failure, picture = @picture
WHERE id = @id AND state = 'writing';

-- name: ListMeetingAnswers :many
SELECT * FROM meeting_answers WHERE meeting_id = @meeting_id ORDER BY n;

-- name: SetMeetingLeftOut :execrows
UPDATE meetings SET left_out = @left_out, updated_at = @now WHERE id = @id;

-- name: ListAnswerNotes :many
-- The notes an answer may read (issue #3006), read here with the meetings; the memory_notes table is the memories' own.
SELECT path, updated_at FROM memory_notes WHERE kind = 'bot' AND name = @bot ORDER BY path;

-- name: ListAnswerMeetings :many
-- The past meetings an answer may read, the newest first: each that has ended and was heard.
SELECT id, title, created_at FROM meetings WHERE state = 'transcribed' ORDER BY created_at DESC, id DESC;

-- name: ListNotesToIndex :many
-- The notes whose passages are to be written, but those left out (a JSON array of paths).
SELECT n.path FROM memory_notes n
WHERE n.kind = 'bot' AND n.name = @bot
  AND n.path NOT IN (SELECT value FROM json_each(CAST(@left_out AS TEXT)))
  AND NOT EXISTS (SELECT 1 FROM answer_passages p WHERE p.note_bot = n.name AND p.note_path = n.path AND p.stale = 0)
ORDER BY n.path;

-- name: ListMeetingsToIndex :many
-- The past meetings whose passages are to be written, but those left out (a JSON array of ids), the newest first.
SELECT m.id FROM meetings m
WHERE m.state = 'transcribed'
  AND m.id NOT IN (SELECT value FROM json_each(CAST(@left_out AS TEXT)))
  AND NOT EXISTS (SELECT 1 FROM answer_passages p WHERE p.meeting_id = m.id AND p.stale = 0)
ORDER BY m.created_at DESC, m.id DESC;

-- name: DeleteStaleNotePassages :exec
DELETE FROM answer_passages WHERE note_bot = @bot AND note_path = @path AND stale = 1;

-- name: DeleteStaleMeetingPassages :exec
DELETE FROM answer_passages WHERE meeting_id = @meeting_id AND stale = 1;

-- name: CountNotePassages :one
SELECT count(*) FROM answer_passages WHERE note_bot = @bot AND note_path = @path;

-- name: CountMeetingPassages :one
SELECT count(*) FROM answer_passages WHERE meeting_id = @meeting_id;

-- name: InsertAnswerPassage :exec
INSERT INTO answer_passages (meeting_id, note_bot, note_path, text) VALUES (@meeting_id, @note_bot, @note_path, @text);

-- name: SearchAnswerPassages :many
-- The passages the FTS5 query @match finds, the best first by BM25, with its words marked: of the Bot's notes unless
-- @all_notes leaves them out, and of past meetings unless @all_meetings does, but those left out alone (JSON arrays).
SELECT p.meeting_id, p.note_path, m.title, m.created_at,
       CAST(highlight(answer_passages_fts, 0, CAST(@open AS TEXT), CAST(@close AS TEXT)) AS TEXT) AS marked
FROM answer_passages_fts
JOIN answer_passages p ON p.id = answer_passages_fts.rowid
LEFT JOIN meetings m ON m.id = p.meeting_id
WHERE answer_passages_fts = CAST(@match AS TEXT)
  AND p.stale = 0
  AND ((p.note_bot = @bot AND CAST(@all_notes AS INTEGER) = 0
        AND p.note_path NOT IN (SELECT value FROM json_each(CAST(@notes AS TEXT))))
    OR (m.state = 'transcribed' AND CAST(@all_meetings AS INTEGER) = 0
        AND m.id NOT IN (SELECT value FROM json_each(CAST(@meetings AS TEXT)))))
ORDER BY bm25(answer_passages_fts), p.id
LIMIT @lim;
