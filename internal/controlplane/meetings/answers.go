package meetings

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/meetingstore"
)

// The suggestions of a meeting being recorded (issue #3006), as Project Raven answers its "What should I say?"
// (src/main/claudeService.ts:395-646; the request is answer_prompt.go): one answer at a time for a meeting, told as it
// is written, kept with the meeting. Unlike Raven's, which lives in one window, an answer is the meeting's: it is
// written apart from the request that asked it, so a page that closes or loads again finds it, and every page open on
// the meeting is told of it.
//
// Nothing here is waited for by the recording, its end or its notes, and no failure of it reaches them.

// answerTimeout bounds one answer (AI_STREAM_TIMEOUT_MS, src/main/constants.ts:36).
const answerTimeout = 30 * time.Minute

// answering is an answer being written.
type answering struct {
	answer meetingstore.Answer
	cancel context.CancelFunc
}

// SetPrepNote keeps the owner's brief for a meeting's suggestions; the next one follows it. It returns the
// brief as kept.
func (s *Service) SetPrepNote(ctx context.Context, id, note string) (string, error) {
	return s.cfg.Store.SetPrepNote(ctx, id, note)
}

// Ask asks for a suggestion while a meeting is recorded and answers it as it starts being written. While one is being
// written no other is asked: that one is answered, and started is false (Raven's isProcessing, claudeService.ts:404).
func (s *Service) Ask(ctx context.Context, id, action string) (answer meetingstore.Answer, started bool, err error) {
	if action != meetingstore.WhatShouldISay {
		return meetingstore.Answer{}, false, fmt.Errorf("%w: a suggestion is %s", ErrInvalid, meetingstore.WhatShouldISay)
	}

	s.asking.Lock()
	defer s.asking.Unlock()

	if running, ok := s.beingWritten(id); ok {
		return running, false, nil
	}

	subject, err := s.answerSubject(ctx, id)
	if err != nil {
		return meetingstore.Answer{}, false, err
	}

	a := meetingstore.Answer{
		ID: s.cfg.Store.NewAnswerID(), Action: action, Digest: digest(subject), Through: through(subject.Lines),
		Model: answerModel, State: meetingstore.AnswerWriting, CreatedAt: time.Now(),
	}

	writing, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.answerTimeout)

	// Among the ones being written before it is kept, so that no reader takes it for one nobody writes.
	s.mu.Lock()
	s.answering[id] = &answering{answer: a, cancel: cancel}
	s.mu.Unlock()

	if err := s.cfg.Store.StartAnswer(ctx, id, a); err != nil {
		cancel()
		s.answered(id)

		return meetingstore.Answer{}, false, err
	}

	s.tellAnswers(id)

	go func() {
		defer cancel()

		s.writeAnswer(writing, id, a, subject)
	}()

	return a, true, nil
}

// answerSubject reads what a suggestion is asked from: the lines kept in their own words, never their translation,
// and the unfinished words of each track.
func (s *Service) answerSubject(ctx context.Context, id string) (answerSubject, error) {
	// Before the lines: words kept in between are then sent twice, not lost.
	saying := s.saying(id)

	m, lines, err := s.cfg.Store.GetWithLines(ctx, id)
	if err != nil {
		return answerSubject{}, err
	}

	earlier, err := s.Answers(ctx, id)
	if err != nil {
		return answerSubject{}, err
	}

	set, err := s.cfg.Store.GetSettings(ctx)
	if err != nil {
		return answerSubject{}, err
	}

	return answerSubject{
		Kind: m.Kind, UserName: set.UserName, PrepNote: m.PrepNote, Speakers: m.Speakers,
		Lines: lines, Saying: saying, Earlier: earlier,
	}, nil
}

// writeAnswer has the model write an answer and keeps how it ended.
func (s *Service) writeAnswer(ctx context.Context, id string, a meetingstore.Answer, subject answerSubject) {
	text, err := s.askModel(ctx, subject, func(piece string) {
		s.mu.Lock()
		if w := s.answering[id]; w != nil {
			w.answer.Text += piece
		}
		s.mu.Unlock()

		s.tellAnswers(id)
	})

	state, failure := meetingstore.AnswerDone, ""

	if err != nil {
		state, failure = meetingstore.AnswerFailed, answerFailure(err)

		// What came before it failed is kept, told apart from a whole answer.
		if written, ok := s.beingWritten(id); ok && strings.TrimSpace(written.Text) != "" {
			state, text = meetingstore.AnswerCutShort, written.Text
		}

		s.cfg.Logger.WarnContext(ctx, "a suggestion was not written whole",
			slog.String("event", "meetings.answer_failed"), slog.String("meeting_id", id), slog.String("state", state),
			slog.String("reason", failure))
	}

	if err := s.cfg.Store.EndAnswer(context.WithoutCancel(ctx), a.ID, state, text, failure); err != nil {
		s.failed(context.WithoutCancel(ctx), "keeping a suggestion", id, err)
	}

	// After it is kept, so that a reader finds it in one place or the other.
	s.answered(id)
	s.tellAnswers(id)
}

var errNoAnswer = errors.New("the model answered nothing")

func (s *Service) askModel(ctx context.Context, subject answerSubject, onText func(string)) (string, error) {
	maxTokens, _ := s.cfg.Models.MaxOutput(ctx, answerModel)

	body, err := answerRequest(maxTokens, subject)
	if err != nil {
		return "", err
	}

	// Counted on the meetings' key, as the notes are.
	keyID, err := s.cfg.Usage.MeetingsKey(ctx)
	if err != nil {
		return "", err
	}

	text, err := s.cfg.Models.CompleteStream(ctx, keyID, body, onText)
	if err == nil && strings.TrimSpace(text) == "" {
		err = errNoAnswer
	}

	return text, err
}

// answerFailure says why a suggestion failed, in the words Raven says it (anthropicProvider.ts:56-66); trying again is
// pressing the button again.
func answerFailure(err error) string {
	var answered *modelgateway.CompletionError

	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Sprintf("The answer took longer than %d minutes. Try again.", int(answerTimeout.Minutes()))
	case errors.Is(err, modelgateway.ErrNotFound):
		return "The gateway serves no chat model named " + answerModel + ". Connect a Claude subscription on " +
			"Settings → Gateway, then try again."
	case errors.As(err, &answered) && answered.Status == http.StatusTooManyRequests:
		return "Rate limited. Wait a moment and try again."
	case errors.As(err, &answered) && answered.Status == statusOverloaded:
		return "Claude is overloaded. Try again shortly."
	default:
		return "AI error: " + strings.TrimSuffix(err.Error(), ".") + ". Try again."
	}
}

// statusOverloaded is Anthropic's 529.
const statusOverloaded = 529

// answerStopped is what is said of an answer the control plane stopped in.
const answerStopped = "Hypomnema restarted while writing it. Try again."

// Answers returns what was asked in a meeting, in order, the one being written with its text so far.
func (s *Service) Answers(ctx context.Context, id string) ([]meetingstore.Answer, error) {
	all, err := s.cfg.Store.Answers(ctx, id)
	if err != nil {
		return nil, err
	}

	if s.withWritten(id, all) {
		return all, nil
	}

	// One is kept as being written and nobody writes it: it ended since it was read, or the control plane was stopped
	// in it, which reading it again tells apart.
	if all, err = s.cfg.Store.Answers(ctx, id); err != nil {
		return nil, err
	}

	running, ok := s.beingWritten(id)

	for i := range all {
		switch {
		case all[i].State != meetingstore.AnswerWriting:
		case ok && running.ID == all[i].ID:
			all[i].Text = running.Text
		default:
			all[i].State, all[i].Failure = meetingstore.AnswerCutShort, answerStopped
		}
	}

	return all, nil
}

// withWritten puts the text so far into the answer being written; false when another is kept as being written.
func (s *Service) withWritten(id string, all []meetingstore.Answer) bool {
	running, ok := s.beingWritten(id)
	whole := true

	for i := range all {
		switch {
		case all[i].State != meetingstore.AnswerWriting:
		case ok && running.ID == all[i].ID:
			all[i].Text = running.Text
		default:
			whole = false
		}
	}

	return whole
}

func (s *Service) beingWritten(id string) (meetingstore.Answer, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	w, ok := s.answering[id]
	if !ok {
		return meetingstore.Answer{}, false
	}

	return w.answer, true
}

func (s *Service) answered(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	delete(s.answering, id)
}

// stopAnswer stops the answer of a deleted meeting and tells the pages open on it.
func (s *Service) stopAnswer(id string) {
	s.mu.Lock()
	if w, ok := s.answering[id]; ok {
		w.cancel()
	}
	s.mu.Unlock()

	s.tellAnswers(id)
}

// WatchAnswers is signaled each time a meeting's answers change, until stop: the watcher then reads Answers. Signals
// that come while it reads are one, so a slow watcher holds nobody back.
func (s *Service) WatchAnswers(id string) (changed <-chan struct{}, stop func()) {
	c := make(chan struct{}, 1)

	s.mu.Lock()
	s.watching[id] = append(s.watching[id], c)
	s.mu.Unlock()

	return c, func() {
		s.mu.Lock()
		defer s.mu.Unlock()

		s.watching[id] = slices.DeleteFunc(s.watching[id], func(o chan struct{}) bool { return o == c })
		if len(s.watching[id]) == 0 {
			delete(s.watching, id)
		}
	}
}

func (s *Service) tellAnswers(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, c := range s.watching[id] {
		select {
		case c <- struct{}{}:
		default:
		}
	}
}

// heardUnfinished keeps the words a track is hearing and has not kept yet, for a suggestion asked meanwhile. Words told
// after the track was let go (forget) are dropped.
func (s *Service) heardUnfinished(t *Track, speaker, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	key := trackKey(t.id, t.track)
	if s.tracks[key] != t {
		return
	}

	if strings.TrimSpace(text) == "" {
		delete(s.unfinished, key)

		return
	}

	s.unfinished[key] = unfinished{Track: t.track, Speaker: speaker, Text: text}
}

// saying are the unfinished words of a meeting's tracks, the other side's first, as Raven has them.
func (s *Service) saying(id string) []unfinished {
	s.mu.Lock()
	defer s.mu.Unlock()

	var out []unfinished

	for _, track := range []string{meetingstore.TrackTab, meetingstore.TrackMic} {
		if u, ok := s.unfinished[trackKey(id, track)]; ok {
			out = append(out, u)
		}
	}

	return out
}
