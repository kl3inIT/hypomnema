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

// MeetingAnswer is what the control plane asks the model when the owner presses a button or asks a question as p has
// it, once these lines are said.
func MeetingAnswer(p meetings.Press, said []Said) (meetings.AnswerPrompt, error) {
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
				sp = meetingstore.NewVoice(p.Kind, meetingstore.TrackMic, 1)
			case p.Kind != meetingstore.Online:
				sp.Track = meetingstore.TrackMic
			}

			known[s.Who] = sp
			speakers = append(speakers, sp)
		}

		lines = append(lines, meetingstore.Line{N: i + 1, Track: sp.Track, Speaker: sp.Label, Text: s.Text})
	}

	p.Speakers, p.Lines = speakers, lines

	return meetings.AnswerPromptOf(p)
}
