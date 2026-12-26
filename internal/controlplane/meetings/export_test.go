package meetings

import "time"

// SetPublished makes a Service call f in a track's opening, right after the track takes its stream: a test holds
// the opening there to end the meeting meanwhile.
func SetPublished(s *Service, f func()) { s.published = f }

// SetKept makes a Service call f right after an answer's end is kept: a test asks again meanwhile.
func SetKept(s *Service, f func()) { s.kept = f }

// SetLastWords makes a Service wait d for the tracks' last words in place of endWait.
func SetLastWords(s *Service, d time.Duration) { s.lastWords = d }

// SetAnswerTimeout makes a Service bound a suggestion by d in place of answerTimeout.
func SetAnswerTimeout(s *Service, d time.Duration) { s.answerTimeout = d }
