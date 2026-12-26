package clientapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/meetings"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/meetingstore"
)

// The answers of a meeting being recorded (issue #3006, meetings.Service.Ask): the brief they follow, the press or
// question that asks one, and the answers told as they are written, over the Server-Sent Events a chat is told over
// (streamChat).

// SetMeetingPrepNote keeps the brief a meeting's suggestions follow.
func (s *Server) SetMeetingPrepNote(ctx context.Context, req openapi.SetMeetingPrepNoteRequestObject,
) (openapi.SetMeetingPrepNoteResponseObject, error) {
	if s.meetings == nil {
		return nil, errNoMeetings
	}

	kept, err := s.meetings.SetPrepNote(ctx, req.MeetingId, req.Body.PrepNote)
	if err != nil {
		return nil, err
	}

	return openapi.SetMeetingPrepNote200JSONResponse{PrepNote: kept}, nil
}

// ListMeetingSources lists what the owner can leave out of a meeting's suggestions.
func (s *Server) ListMeetingSources(ctx context.Context, _ openapi.ListMeetingSourcesRequestObject,
) (openapi.ListMeetingSourcesResponseObject, error) {
	if s.meetings == nil {
		return nil, errNoMeetings
	}

	notes, past, err := s.meetings.Sources(ctx)
	if err != nil {
		return nil, err
	}

	out := openapi.MeetingSources{
		Notes:    make([]openapi.MeetingSourceNote, 0, len(notes)),
		Meetings: make([]openapi.MeetingSourceMeeting, 0, len(past)),
	}
	for _, n := range notes {
		out.Notes = append(out.Notes, openapi.MeetingSourceNote{Path: n.Note, UpdatedAt: n.At})
	}

	for _, m := range past {
		out.Meetings = append(out.Meetings, openapi.MeetingSourceMeeting{Id: m.Meeting, Title: m.Title, CreatedAt: m.At})
	}

	return openapi.ListMeetingSources200JSONResponse(out), nil
}

// SetMeetingLeftOut keeps what the owner leaves out of a meeting's suggestions.
func (s *Server) SetMeetingLeftOut(ctx context.Context, req openapi.SetMeetingLeftOutRequestObject,
) (openapi.SetMeetingLeftOutResponseObject, error) {
	if s.meetings == nil {
		return nil, errNoMeetings
	}

	var was *meetingstore.LeftOut
	if req.Body.Was != nil {
		was = new(leftOutIn(*req.Body.Was))
	}

	kept, err := s.meetings.SetLeftOut(ctx, req.MeetingId, leftOutIn(req.Body.LeftOut), was)
	if err != nil {
		return nil, err
	}

	return openapi.SetMeetingLeftOut200JSONResponse(leftOutOut(kept)), nil
}

func leftOutIn(l openapi.MeetingLeftOut) meetingstore.LeftOut {
	return meetingstore.LeftOut{
		Memory: l.Memory, AllNotes: l.AllNotes, AllMeetings: l.AllMeetings, Notes: l.Notes, Meetings: l.Meetings,
	}
}

func leftOutOut(l meetingstore.LeftOut) openapi.MeetingLeftOut {
	return openapi.MeetingLeftOut{
		Memory: l.Memory, AllNotes: l.AllNotes, AllMeetings: l.AllMeetings,
		Notes: append([]string{}, l.Notes...), Meetings: append([]string{}, l.Meetings...),
	}
}

// AskMeeting presses a button of the thread or asks a question.
func (s *Server) AskMeeting(ctx context.Context, req openapi.AskMeetingRequestObject,
) (openapi.AskMeetingResponseObject, error) {
	if s.meetings == nil {
		return nil, errNoMeetings
	}

	ask := meetings.Ask{Action: string(req.Body.Action), Question: val(req.Body.Question), Picture: val(req.Body.Picture)}
	a, started, err := s.meetings.Ask(ctx, req.MeetingId, ask)
	if err != nil {
		return nil, err
	}

	if !started {
		return openapi.AskMeeting200JSONResponse(meetingAnswerOut(a)), nil
	}

	return openapi.AskMeeting201JSONResponse(meetingAnswerOut(a)), nil
}

// ListMeetingAnswers lists what was asked in a meeting.
func (s *Server) ListMeetingAnswers(ctx context.Context, req openapi.ListMeetingAnswersRequestObject,
) (openapi.ListMeetingAnswersResponseObject, error) {
	if s.meetings == nil {
		return nil, errNoMeetings
	}

	all, err := s.meetings.Answers(ctx, req.MeetingId)
	if err != nil {
		return nil, err
	}

	out := openapi.MeetingAnswerList{Data: make([]openapi.MeetingAnswer, 0, len(all))}
	for _, a := range all {
		out.Data = append(out.Data, meetingAnswerOut(a))
	}

	return openapi.ListMeetingAnswers200JSONResponse(out), nil
}

func meetingAnswerOut(a meetingstore.Answer) openapi.MeetingAnswer {
	return openapi.MeetingAnswer{
		Id: a.ID, N: a.N, Action: openapi.MeetingAnswerAction(a.Action), Question: optional(a.Question),
		Picture: a.Picture, State: openapi.MeetingAnswerState(a.State), Text: a.Text,
		Failure: optional(a.Failure), CreatedAt: a.CreatedAt,
	}
}

// StreamMeetingAnswers sends a meeting's answers, then each one again as it changes.
func (s *Server) StreamMeetingAnswers(ctx context.Context, req openapi.StreamMeetingAnswersRequestObject,
) (openapi.StreamMeetingAnswersResponseObject, error) {
	if s.meetings == nil {
		return nil, errNoMeetings
	}

	// A meeting that is not there is answered 404, not as a stream.
	if _, err := s.meetings.Answers(ctx, req.MeetingId); err != nil {
		return nil, err
	}

	return meetingAnswerStream(func(w http.ResponseWriter) error {
		return s.streamMeetingAnswers(ctx, w, req.MeetingId)
	}), nil
}

type meetingAnswerStream func(w http.ResponseWriter) error

func (f meetingAnswerStream) VisitStreamMeetingAnswersResponse(w http.ResponseWriter) error {
	return f(w)
}

func (s *Server) streamMeetingAnswers(ctx context.Context, w http.ResponseWriter, id string) error {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return fmt.Errorf("%w: streaming is not supported here", orchestration.ErrUnavailable)
	}

	// Watched before the first read, so no change in between is missed.
	changed, stop := s.meetings.WatchAnswers(id)
	defer stop()

	heartbeat := time.NewTicker(s.heartbeat)
	defer heartbeat.Stop()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	// What this stream sent of each answer: its state, whether with a picture, and how much of its text, which only
	// grows.
	type seen struct {
		state   string
		picture bool
		text    int
	}

	sent := map[string]seen{}

	send := func() bool {
		all, err := s.meetings.Answers(ctx, id)
		if err != nil {
			if ctx.Err() == nil && !errors.Is(err, orchestration.ErrNotFound) {
				s.logger.ErrorContext(ctx, "meeting answers stream failed",
					slog.String("event", "clientapi.meeting_answers_stream_failed"), slog.String("error", err.Error()))
			}

			return false
		}

		for _, a := range all {
			now := seen{state: a.State, picture: a.Picture, text: len(a.Text)}
			if was, ok := sent[a.ID]; ok && was == now {
				continue
			}

			if !writeSSE(w, "", meetingAnswerOut(a), "answer") {
				return false
			}

			sent[a.ID] = now
		}

		flusher.Flush()

		return true
	}

	if !send() || !writeSSE(w, "", nil, "ready") {
		return nil
	}

	flusher.Flush()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-s.stop:
			return nil
		case <-changed:
			if !send() {
				return nil
			}
		case <-heartbeat.C:
			if _, err := io.WriteString(w, ": heartbeat\n\n"); err != nil {
				return nil
			}

			flusher.Flush()
		}
	}
}
