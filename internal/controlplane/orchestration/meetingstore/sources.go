package meetingstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/storeutil"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/storeerr"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/wordsearch"
)

// What an answer may read besides the call (issue #3006): the memory about the owner, the main Bot's notes and the
// past meetings, less what the owner left out of the meeting; and the passages of the notes and meetings, kept as
// Project Raven keeps its sessions' chunks (src/main/services/sessionIndexService.ts) and found by words.

// Bounds of what is left out: how many notes or meetings, and how long a path or an id.
const (
	maxLeftOut     = 2000
	maxLeftOutName = 200
)

// LeftOut is what the owner left out of a meeting's answers: a kind of source whole, or notes by path and meetings by
// id. Naming what is out, it leaves a source made later in, unless its kind is out, and a name that is gone does
// nothing.
type LeftOut struct {
	Memory      bool     `json:"memory,omitempty"`
	AllNotes    bool     `json:"all_notes,omitempty"`
	AllMeetings bool     `json:"all_meetings,omitempty"`
	Notes       []string `json:"notes,omitempty"`
	Meetings    []string `json:"meetings,omitempty"`
}

// encode checks what is left out and writes it as it is kept, each name once.
func (l LeftOut) encode() (string, error) {
	for _, names := range []*[]string{&l.Notes, &l.Meetings} {
		if len(*names) > maxLeftOut {
			return "", fmt.Errorf("%w: at most %d notes or meetings are left out by name", storeerr.ErrInvalid, maxLeftOut)
		}

		for _, name := range *names {
			if name == "" || utf8.RuneCountInString(name) > maxLeftOutName {
				return "", fmt.Errorf("%w: a source left out is named by 1 to %d characters", storeerr.ErrInvalid,
					maxLeftOutName)
			}
		}

		sorted := slices.Sorted(slices.Values(*names))
		*names = slices.Compact(sorted)
	}

	raw, err := json.Marshal(l)
	if err != nil {
		return "", fmt.Errorf("encoding what is left out: %w", err)
	}

	return string(raw), nil
}

func leftOutOf(raw string) LeftOut {
	var l LeftOut
	_ = json.Unmarshal([]byte(raw), &l)

	return l
}

// SetLeftOut keeps what is left out of a meeting's answers and returns it as kept. was is the choice it was made from,
// nil to replace any: when another is kept by now, made in another page, it is a conflict and nothing is changed.
func (s *Store) SetLeftOut(ctx context.Context, id string, l LeftOut, was *LeftOut) (LeftOut, error) {
	raw, err := l.encode()
	if err != nil {
		return LeftOut{}, err
	}

	var from string
	if was != nil {
		if from, err = was.encode(); err != nil {
			return LeftOut{}, err
		}
	}

	if err := s.write(ctx, func(q *store.Queries, now int64) error {
		if was != nil {
			m, err := q.GetMeeting(ctx, id)
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("%w: meeting %s", storeerr.ErrNotFound, id)
			}

			if err != nil {
				return fmt.Errorf("reading what is left out of meeting %s: %w", id, err)
			}

			if m.LeftOut != from {
				return fmt.Errorf("%w: what is left out was changed elsewhere; look at it and choose again",
					storeerr.ErrConflict)
			}
		}

		n, err := q.SetMeetingLeftOut(ctx, store.SetMeetingLeftOutParams{LeftOut: raw, Now: now, ID: id})
		if err != nil {
			return fmt.Errorf("storing what is left out of meeting %s: %w", id, err)
		}

		if n == 0 {
			return fmt.Errorf("%w: meeting %s", storeerr.ErrNotFound, id)
		}

		return nil
	}); err != nil {
		return LeftOut{}, err
	}

	return leftOutOf(raw), nil
}

// Source is a note, by its path, or a past meeting, by its id and title, an answer may read.
type Source struct {
	Note           string
	Meeting, Title string
	// At is when the note was last written, or the meeting held.
	At time.Time
}

// Sources are the notes of a Bot, by path, and the past meetings, the newest first.
func (s *Store) Sources(ctx context.Context, bot string) (notes, meetings []Source, err error) {
	q := s.read()

	noteRows, err := q.ListAnswerNotes(ctx, bot)
	if err != nil {
		return nil, nil, fmt.Errorf("listing the notes an answer may read: %w", err)
	}

	for _, r := range noteRows {
		notes = append(notes, Source{Note: r.Path, At: storeutil.Millis(r.UpdatedAt)})
	}

	meetingRows, err := q.ListAnswerMeetings(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("listing the meetings an answer may read: %w", err)
	}

	for _, r := range meetingRows {
		meetings = append(meetings, Source{Meeting: r.ID, Title: r.Title, At: storeutil.Millis(r.CreatedAt)})
	}

	return notes, meetings, nil
}

// Cut makes the passages of a note's text and of a past meeting.
type Cut struct {
	Note    func(text string) []string
	Meeting func(m Meeting, lines []Line, items []Item) []string
}

// IndexPassages writes the passages of each note of a Bot and each past meeting never read or changed since (the
// answer_sources migration marks those), one source at a time. What is left out is not read. Each source is read and its passages written in one transaction, so a change comes before or
// after both. It wakes no reader: nothing shown changes.
func (s *Store) IndexPassages(ctx context.Context, bot string, left LeftOut, cut Cut) error {
	if !left.AllNotes {
		paths, err := s.read().ListNotesToIndex(ctx, store.ListNotesToIndexParams{Bot: bot, LeftOut: names(left.Notes)})
		if err != nil {
			return fmt.Errorf("listing the notes to index: %w", err)
		}

		for _, path := range paths {
			if err := s.indexNote(ctx, bot, path, cut); err != nil {
				return err
			}
		}
	}

	if left.AllMeetings {
		return nil
	}

	ids, err := s.read().ListMeetingsToIndex(ctx, names(left.Meetings))
	if err != nil {
		return fmt.Errorf("listing the meetings to index: %w", err)
	}

	for _, id := range ids {
		if err := s.indexMeeting(ctx, id, cut); err != nil {
			return err
		}
	}

	return nil
}

func (s *Store) quietWrite(ctx context.Context, fn func(q *store.Queries) error) error {
	return storeutil.Write(ctx, s.db, s.clock, func() {}, func(q *store.Queries, _ int64) error { return fn(q) })
}

func (s *Store) indexNote(ctx context.Context, bot, path string, cut Cut) error {
	return s.quietWrite(ctx, func(q *store.Queries) error {
		of := store.InsertAnswerPassageParams{NoteBot: text(bot), NotePath: text(path)}

		if err := q.DeleteStaleNotePassages(ctx, store.DeleteStaleNotePassagesParams{
			Bot: of.NoteBot, Path: of.NotePath,
		}); err != nil {
			return fmt.Errorf("deleting the stale passages of a note: %w", err)
		}

		kept, err := q.CountNotePassages(ctx, store.CountNotePassagesParams{Bot: of.NoteBot, Path: of.NotePath})
		if err != nil {
			return fmt.Errorf("counting the passages of a note: %w", err)
		}

		row, err := q.GetMemoryNote(ctx, store.GetMemoryNoteParams{Kind: "bot", Name: bot, Path: path})
		if errors.Is(err, sql.ErrNoRows) || kept > 0 {
			return nil
		}

		if err != nil {
			return fmt.Errorf("reading a note to index: %w", err)
		}

		return insertPassages(ctx, q, of, cut.Note(row.Text))
	})
}

func (s *Store) indexMeeting(ctx context.Context, id string, cut Cut) error {
	return s.quietWrite(ctx, func(q *store.Queries) error {
		of := store.InsertAnswerPassageParams{MeetingID: text(id)}

		if err := q.DeleteStaleMeetingPassages(ctx, of.MeetingID); err != nil {
			return fmt.Errorf("deleting the stale passages of meeting %s: %w", id, err)
		}

		kept, err := q.CountMeetingPassages(ctx, of.MeetingID)
		if err != nil {
			return fmt.Errorf("counting the passages of meeting %s: %w", id, err)
		}

		if _, err := q.GetMeeting(ctx, id); errors.Is(err, sql.ErrNoRows) || kept > 0 {
			return nil
		}

		m, err := s.get(ctx, q, id)
		if err != nil {
			return err
		}

		lines, err := linesOf(ctx, q, id)
		if err != nil {
			return err
		}

		items, err := itemsOf(ctx, q, id)
		if err != nil {
			return err
		}

		return insertPassages(ctx, q, of, cut.Meeting(m, lines, items))
	})
}

func insertPassages(ctx context.Context, q *store.Queries, of store.InsertAnswerPassageParams, texts []string) error {
	if len(texts) == 0 {
		texts = []string{""}
	}

	for _, t := range texts {
		of.Text = t

		if err := q.InsertAnswerPassage(ctx, of); err != nil {
			return fmt.Errorf("storing a passage: %w", err)
		}
	}

	return nil
}

// Passage is a piece of a note or of a past meeting found for an answer.
type Passage struct {
	Source

	Text string
}

// SearchPassages finds the passages that share enough words with a text (wordsearch.Any and Enough), the best first,
// at most most: those of a Bot's notes and of the past meetings, but what is left out.
func (s *Store) SearchPassages(ctx context.Context, bot, query string, left LeftOut, most int) ([]Passage, error) {
	match, terms := wordsearch.Any(query, 0)
	if match == "" {
		return nil, nil
	}

	rows, err := s.read().SearchAnswerPassages(ctx, store.SearchAnswerPassagesParams{
		Open: wordsearch.HitOpen, Close: wordsearch.HitClose, Match: match, Bot: text(bot),
		AllNotes: flag(left.AllNotes), Notes: names(left.Notes),
		AllMeetings: flag(left.AllMeetings), Meetings: names(left.Meetings),
		// More than asked, as some share too few words (Recall in orchestration/chatsearch.go).
		Lim: int64(most * 3),
	})
	if err != nil {
		return nil, fmt.Errorf("searching the notes and meetings: %w", err)
	}

	var out []Passage

	for _, r := range rows {
		if len(out) == most {
			break
		}

		if !wordsearch.Enough(terms, r.Marked) {
			continue
		}

		p := Passage{Text: wordsearch.Plain(r.Marked), Source: Source{
			Note: r.NotePath.String, Meeting: r.MeetingID.String, Title: r.Title.String,
		}}
		if r.CreatedAt.Valid {
			p.At = storeutil.Millis(r.CreatedAt.Int64)
		}

		out = append(out, p)
	}

	return out, nil
}

// names is a list as the queries take it, a JSON array: for none an empty one, since null would match nothing.
func names(list []string) string {
	raw, err := json.Marshal(list)
	if err != nil || len(list) == 0 {
		return "[]"
	}

	return string(raw)
}

func itemsOf(ctx context.Context, q *store.Queries, id string) ([]Item, error) {
	rows, err := q.ListMeetingItems(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("reading the items of meeting %s: %w", id, err)
	}

	out := make([]Item, 0, len(rows))
	for _, r := range rows {
		out = append(out, itemOf(r))
	}

	return out, nil
}
