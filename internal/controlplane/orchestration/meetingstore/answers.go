package meetingstore

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/storeutil"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/storeerr"
)

// The prep note of a meeting recorded live and what its owner asked while it ran, each with its answer (issue #3006):
// Raven's mode text and its thread (project-raven src/main/claudeService.ts), kept with the meeting.

// WhatShouldISay asks for the words the owner can say next.
const WhatShouldISay = "what_should_i_say"

// Where an answer stands: being written, whole, ended before it was whole with what came of it kept, or failed with
// nothing of it.
const (
	AnswerWriting  = "writing"
	AnswerDone     = "done"
	AnswerCutShort = "cut_short"
	AnswerFailed   = "failed"
)

// MaxPrepNote bounds a prep note, in characters.
const MaxPrepNote = 10_000

// Answer is one press of a suggestion's button and what the model answered.
type Answer struct {
	ID     string
	Action string
	// Digest is how the request is replayed to the model in a later one.
	Digest string
	// Through is the number of the last line the request was sent, 0 for none.
	Through int
	Model   string
	State   string
	Text    string
	// Failure says why it failed or was cut short.
	Failure   string
	CreatedAt time.Time
}

func cleanPrepNote(note string) (string, error) {
	note = strings.TrimSpace(note)
	if utf8.RuneCountInString(note) > MaxPrepNote {
		return "", fmt.Errorf("%w: a prep note is at most %d characters", storeerr.ErrInvalid, MaxPrepNote)
	}

	return note, nil
}

// SetPrepNote keeps a meeting's prep note, empty for none, and returns it as kept.
func (s *Store) SetPrepNote(ctx context.Context, id, note string) (string, error) {
	note, err := cleanPrepNote(note)
	if err != nil {
		return "", err
	}

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		n, err := q.SetMeetingPrepNote(ctx, store.SetMeetingPrepNoteParams{PrepNote: note, Now: now, ID: id})
		if err != nil {
			return fmt.Errorf("storing the prep note of meeting %s: %w", id, err)
		}

		if n == 0 {
			return fmt.Errorf("%w: meeting %s", storeerr.ErrNotFound, id)
		}

		return nil
	})
	if err != nil {
		return "", err
	}

	return note, nil
}

// NewAnswerID is the id of an answer about to be asked.
func (s *Store) NewAnswerID() string { return s.newID("mta") }

// StartAnswer keeps a request whose answer is being written; refused once the meeting is no longer recording.
func (s *Store) StartAnswer(ctx context.Context, meetingID string, a Answer) error {
	return s.write(ctx, func(q *store.Queries, now int64) error {
		n, err := q.InsertMeetingAnswer(ctx, store.InsertMeetingAnswerParams{
			ID: a.ID, MeetingID: meetingID, Action: a.Action, Digest: a.Digest, Through: int64(a.Through),
			Model: a.Model, Now: now,
		})
		if err != nil {
			return fmt.Errorf("storing a request of meeting %s: %w", meetingID, err)
		}

		if n == 0 {
			return fmt.Errorf("%w: meeting %s is not recording", storeerr.ErrConflict, meetingID)
		}

		return nil
	})
}

// EndAnswer keeps how an answer ended, once; one deleted with its meeting keeps nothing.
func (s *Store) EndAnswer(ctx context.Context, id, state, text, failure string) error {
	return s.write(ctx, func(q *store.Queries, _ int64) error {
		if err := q.EndMeetingAnswer(ctx, store.EndMeetingAnswerParams{
			State: state, Text: text, Failure: clip(failure, 2000), ID: id,
		}); err != nil {
			return fmt.Errorf("storing answer %s: %w", id, err)
		}

		return nil
	})
}

// Answers returns what was asked in a meeting, in order.
func (s *Store) Answers(ctx context.Context, meetingID string) ([]Answer, error) {
	q := s.read()

	if _, err := q.GetMeeting(ctx, meetingID); err != nil {
		return nil, storeutil.NotFound(err, "meeting", meetingID)
	}

	rows, err := q.ListMeetingAnswers(ctx, meetingID)
	if err != nil {
		return nil, fmt.Errorf("reading the answers of meeting %s: %w", meetingID, err)
	}

	out := make([]Answer, 0, len(rows))
	for _, r := range rows {
		out = append(out, Answer{
			ID: r.ID, Action: r.Action, Digest: r.Digest, Through: int(r.Through), Model: r.Model, State: r.State,
			Text: r.Text, Failure: r.Failure, CreatedAt: storeutil.Millis(r.CreatedAt),
		})
	}

	return out, nil
}
