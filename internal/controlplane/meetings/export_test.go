package meetings

import (
	"context"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/meetingstore"
)

// SetPublished makes a Service call f in a track's opening, right after the track takes its stream: a test holds
// the opening there to end the meeting meanwhile.
func SetPublished(s *Service, f func()) { s.published = f }

// SetKept makes a Service call f right after an answer's end is kept: a test asks again meanwhile.
func SetKept(s *Service, f func()) { s.kept = f }

// SetLastWords makes a Service wait d for the tracks' last words in place of endWait.
func SetLastWords(s *Service, d time.Duration) { s.lastWords = d }

// SetSourcesTimeout makes a Service bound reading an answer's sources by d in place of sourcesTimeout.
func SetSourcesTimeout(s *Service, d time.Duration) { s.sourcesTimeout = d }

// EndAnswerLimit makes a Service's suggestions reach their time limit when the returned function is called, in place of
// after answerTimeout.
func EndAnswerLimit(s *Service) (end func()) {
	reached := make(chan struct{})
	s.limitAnswer = func(ctx context.Context) (context.Context, context.CancelFunc) {
		return context.WithCancel(limited{Context: ctx, reached: reached})
	}

	return func() { close(reached) }
}

// limited is a context whose deadline passes when reached is closed.
type limited struct {
	context.Context //nolint:containedctx // The test ends it as a deadline does, at a point it picks.

	reached chan struct{}
}

func (l limited) Done() <-chan struct{} { return l.reached }

func (l limited) Err() error {
	select {
	case <-l.reached:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// IndexSources writes the passages of the notes and past meetings that have none.
func IndexSources(ctx context.Context, s *Service) { s.indexSources(ctx) }

// Passages are the texts found for a question.
func Passages(ctx context.Context, s *Service, question string, left meetingstore.LeftOut) ([]string, error) {
	found, _, err := s.passages(ctx, answerSubject{Question: question, LeftOut: left})

	texts := make([]string, 0, len(found))
	for _, r := range found {
		texts = append(texts, r.text)
	}

	return texts, err
}
