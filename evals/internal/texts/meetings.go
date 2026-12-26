package texts

import (
	"github.com/kl3inIT/hypomnema/internal/controlplane/meetings"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/meetingstore"
)

// Said is a line of a meeting: who said it, "You" for the owner online, and the words.
type Said struct {
	Who  string `json:"who"`
	Text string `json:"text"`
}

// Suggestion is what the control plane asks the model when the owner presses "What should I say?" in a meeting of
// kind (online or in_person) with this prep note, once these lines are said and after the earlier presses.
func Suggestion(kind, prepNote string, said []Said, earlier []meetings.EarlierPress) meetings.AnswerPrompt {
	var (
		speakers []meetingstore.Speaker
		lines    []meetingstore.Line
		known    = map[string]meetingstore.Speaker{}
	)

	for i, s := range said {
		sp, ok := known[s.Who]
		if !ok {
			sp = meetingstore.Speaker{Track: meetingstore.TrackTab, Label: s.Who, Position: len(known) + 1, Name: s.Who}

			switch {
			case s.Who == meetingstore.You:
				sp = meetingstore.NewVoice(kind, meetingstore.TrackMic, 1)
			case kind != meetingstore.Online:
				sp.Track = meetingstore.TrackMic
			}

			known[s.Who] = sp
			speakers = append(speakers, sp)
		}

		lines = append(lines, meetingstore.Line{N: i + 1, Track: sp.Track, Speaker: sp.Label, Text: s.Text})
	}

	return meetings.AnswerPromptOf(kind, prepNote, speakers, lines, earlier)
}
