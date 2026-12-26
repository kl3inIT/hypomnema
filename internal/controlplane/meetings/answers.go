package meetings

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/meetingstore"
)

// The answers of a meeting being recorded (issue #3006), as Project Raven answers its buttons and a typed question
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

// MaxPicture bounds the picture of a request, in bytes: 5 MB in base64, the least any of Claude's platforms takes
// (https://platform.claude.com/docs/en/build-with-claude/vision, 2026-12-26).
const MaxPicture = 3_750_000

// Ask is what the owner asks: a button, or meetingstore.Question with its words, and with Assist or a question the
// shared tab as it is now, when there is one.
type Ask struct {
	Action, Question string
	Picture          []byte
}

// picture is an image the model can be sent. Its bytes go to the model and nowhere else.
type picture struct {
	mediaType string
	data      []byte
}

func (p *picture) dataURL() string {
	return "data:" + p.mediaType + ";base64," + base64.StdEncoding.EncodeToString(p.data)
}

// pictureOf reads an image's type from its bytes, one of those Claude reads; nil for no bytes.
func pictureOf(data []byte) (*picture, error) {
	if len(data) == 0 {
		return nil, nil //nolint:nilnil // no picture is not an error.
	}

	if len(data) > MaxPicture {
		return nil, fmt.Errorf("%w: a picture is at most %d bytes", ErrInvalid, MaxPicture)
	}

	switch t := http.DetectContentType(data); t {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		return &picture{mediaType: t, data: data}, nil
	default:
		return nil, fmt.Errorf("%w: a picture is a PNG, JPEG, WebP or GIF image", ErrInvalid)
	}
}

// clean checks what is asked and trims a question.
func (a Ask) clean() (Ask, *picture, error) {
	a.Question = strings.TrimSpace(a.Question)

	_, button := buttons[a.Action]

	switch asks := a.Action == meetingstore.Question; {
	case !asks && !button:
		return a, nil, fmt.Errorf("%w: nothing is asked by that name", ErrInvalid)
	case asks && a.Question == "":
		return a, nil, fmt.Errorf("%w: the question is empty", ErrInvalid)
	case !asks && a.Question != "":
		return a, nil, fmt.Errorf("%w: only a question has words", ErrInvalid)
	case utf8.RuneCountInString(a.Question) > meetingstore.MaxQuestion:
		return a, nil, fmt.Errorf("%w: a question is at most %d characters", ErrInvalid, meetingstore.MaxQuestion)
	case len(a.Picture) > 0 && !asks && a.Action != meetingstore.Assist:
		return a, nil, fmt.Errorf("%w: a picture goes only with Assist or a question", ErrInvalid)
	}

	pic, err := pictureOf(a.Picture)

	return a, pic, err
}

// Ask asks for an answer while a meeting is recorded and returns it as it starts being written. While one is being
// written no other is asked, whatever it asks: that one is returned, and started is false (Raven's isProcessing,
// claudeService.ts:404).
func (s *Service) Ask(ctx context.Context, id string, ask Ask) (answer meetingstore.Answer, started bool, err error) {
	ask, pic, err := ask.clean()
	if err != nil {
		return meetingstore.Answer{}, false, err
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

	subject.Action, subject.Question, subject.Picture = ask.Action, ask.Question, pic

	// Raven has the button only under a whole answer (OverlayWindow.tsx:1248).
	if ask.Action == meetingstore.TellMeMore && subject.recording && len(replayed(subject.Earlier)) == 0 {
		return meetingstore.Answer{}, false, fmt.Errorf("%w: there is no answer yet to tell more about", ErrInvalid)
	}

	a := meetingstore.Answer{
		ID: s.cfg.Store.NewAnswerID(), Action: ask.Action, Question: ask.Question,
		Digest: digest(subject), Through: through(subject.Lines), Model: subject.Model, State: meetingstore.AnswerWriting,
	}

	writing, cancel := s.limitAnswer(context.WithoutCancel(ctx))

	// Among the ones being written before it is kept, so that no reader takes it for one nobody writes.
	s.mu.Lock()
	s.answering[id] = &answering{answer: a, cancel: cancel}
	s.mu.Unlock()

	if a, err = s.cfg.Store.StartAnswer(ctx, id, a); err != nil {
		cancel()
		s.answered(id)

		return meetingstore.Answer{}, false, err
	}

	s.mu.Lock()
	if w := s.answering[id]; w != nil {
		w.answer = a
	}
	s.mu.Unlock()

	s.tellAnswers(id)

	go func() {
		defer cancel()

		s.writeAnswer(writing, id, subject)
	}()

	return a, true, nil
}

// answerSubject reads what an answer is asked from: the lines kept in their own words, never their translation,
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
		Model: cmp.Or(set.AnswerModel, DefaultAnswerModel), Kind: m.Kind, UserName: set.UserName, PrepNote: m.PrepNote,
		LeftOut: m.LeftOut, Speakers: m.Speakers, Lines: lines, Saying: saying, Earlier: earlier,
		recording: m.State == meetingstore.Recording,
	}, nil
}

// writeAnswer has the model write an answer and keeps how it ended.
func (s *Service) writeAnswer(ctx context.Context, id string, subject answerSubject) {
	subject.References = s.references(ctx, id, subject)

	asking := ctx
	if subject.Picture != nil {
		asking = modelgateway.WithGiven(ctx, func() { s.pictured(ctx, id, true) })
	}

	text, err := s.askModel(asking, subject, func(piece string) {
		s.writing(id, func(a *meetingstore.Answer) { a.Text += piece })
	})

	// A model that reads no picture, or not this one, is asked once more without it, as Hermes does and the gateway's
	// Messages route after it (modelgateway omitRefusedImages): the thread then says of none.
	if subject.Picture != nil && refusedWithPicture(err) {
		s.cfg.Logger.InfoContext(ctx, "a picture was refused; asking again without it",
			slog.String("event", "meetings.picture_refused"), slog.String("meeting_id", id))

		subject.Picture = nil
		s.pictured(ctx, id, false)

		text, err = s.askModel(ctx, subject, func(piece string) {
			s.writing(id, func(a *meetingstore.Answer) { a.Text += piece })
		})
	}

	written, _ := s.beingWritten(id)
	partly := written.Text
	written.State, written.Text = meetingstore.AnswerDone, text

	if err != nil {
		written.State, written.Failure = meetingstore.AnswerFailed, answerFailure(err, subject.Model)

		// What came before it failed is kept, told apart from a whole answer.
		if strings.TrimSpace(partly) != "" {
			written.State, written.Text = meetingstore.AnswerCutShort, partly
		}

		s.cfg.Logger.WarnContext(ctx, "an answer was not written whole",
			slog.String("event", "meetings.answer_failed"), slog.String("meeting_id", id),
			slog.String("state", written.State), slog.String("reason", written.Failure))
	}

	// A reader who finds it ended may ask at once: a press waits until this one is let go (issue #3015).
	s.asking.Lock()

	if err := s.cfg.Store.EndAnswer(context.WithoutCancel(ctx), written); err != nil {
		s.failed(context.WithoutCancel(ctx), "keeping an answer", id, err)
	}

	if s.kept != nil {
		s.kept()
	}

	// After it is kept, so that a reader finds it in one place or the other.
	s.answered(id)
	s.asking.Unlock()
	s.tellAnswers(id)
}

// writing changes the answer being written and tells the pages.
func (s *Service) writing(id string, change func(*meetingstore.Answer)) {
	s.mu.Lock()
	if w := s.answering[id]; w != nil {
		change(&w.answer)
	}
	s.mu.Unlock()

	s.tellAnswers(id)
}

// pictured says in the thread whether a picture was sent, as a provider is given it or refuses it, and keeps that at
// once: an answer the control plane is stopped in says the same.
func (s *Service) pictured(ctx context.Context, id string, sent bool) {
	answer, ok := s.beingWritten(id)
	if !ok || answer.Picture == sent {
		return
	}

	s.writing(id, func(a *meetingstore.Answer) { a.Picture = sent })

	if err := s.cfg.Store.AnswerPictured(context.WithoutCancel(ctx), answer.ID, sent); err != nil {
		s.failed(ctx, "keeping whether a picture was sent", id, err)
	}
}

// refusedWithPicture says a provider refused a request with a picture in a way the picture can be the reason of: its
// model reads none, or this one is not to its liking. Nothing of an answer was told.
func refusedWithPicture(err error) bool {
	refused, ok := errors.AsType[*modelgateway.CompletionError](err)
	if !ok {
		return false
	}

	switch refused.Status {
	case http.StatusBadRequest, http.StatusNotFound, http.StatusRequestEntityTooLarge,
		http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity:
		return true
	default:
		return false
	}
}

var errNoAnswer = errors.New("the model answered nothing")

func (s *Service) askModel(ctx context.Context, subject answerSubject, onText func(string)) (string, error) {
	maxTokens, _ := s.cfg.Models.MaxOutput(ctx, subject.Model)

	body, err := answerRequest(maxTokens, s.cfg.Models.EffortFor(ctx, subject.Model, answerEffort), subject)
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

// answerFailure says why an answer of a model failed, in the words Raven says it (anthropicProvider.ts:56-66); trying
// again is pressing the button again. A model the gateway no longer serves is named with the setting, as the notes'
// is, and no other is asked in its place, where Raven falls back to its default (types.ts, resolveCatalogModel).
func answerFailure(err error, model string) string {
	var answered *modelgateway.CompletionError

	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Sprintf("The answer took longer than %d minutes. Try again.", int(answerTimeout.Minutes()))
	case errors.Is(err, modelgateway.ErrNotFound),
		// No account has the model any more.
		errors.As(err, &answered) && answered.Status == http.StatusNotFound:
		pick := "Pick another"
		if model == DefaultAnswerModel {
			pick = "Connect a Claude subscription on Settings → Gateway, or pick another"
		}

		return "The gateway serves no chat model named " + model + ". " + pick +
			" under Suggestions model in Meetings → Settings, then try again."
	case errors.Is(err, modelgateway.ErrNoAccount):
		return "No account that can be used is left for " + model + ". Connect or enable one on Settings → Gateway, " +
			"or pick another model under Suggestions model in Meetings → Settings, then try again."
	case errors.As(err, &answered) && answered.Status == http.StatusTooManyRequests:
		return "Rate limited. Wait a moment and try again."
	case errors.As(err, &answered) && answered.Status == statusOverloaded:
		return "The model is overloaded. Try again shortly."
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
			all[i].Text, all[i].Picture = running.Text, running.Picture
		default:
			all[i].State, all[i].Failure = meetingstore.AnswerCutShort, answerStopped
		}
	}

	return all, nil
}

// withWritten puts what is told so far into the answer being written; false when another is kept as being written.
func (s *Service) withWritten(id string, all []meetingstore.Answer) bool {
	running, ok := s.beingWritten(id)
	whole := true

	for i := range all {
		switch {
		case all[i].State != meetingstore.AnswerWriting:
		case ok && running.ID == all[i].ID:
			all[i].Text, all[i].Picture = running.Text, running.Picture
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
