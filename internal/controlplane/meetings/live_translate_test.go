package meetings_test

import (
	"context"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/meetings"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/meetingstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/speech"
	"github.com/kl3inIT/hypomnema/internal/controlplane/speech/speechtest"
)

// A live meeting kept with each line's translation (issue #3006, item 1).

// translatingSoniox hears "We ship on Friday." in each stream's first half second, "Agreed." at its end, and
// translates the first once its line was closed.
func translatingSoniox() *speechtest.Realtime {
	first := firstHalfSecond()

	return &speechtest.Realtime{
		Answer: func(stream int, _ map[string]any, received int) ([]string, bool) {
			if !first(stream, received) {
				return nil, false
			}

			return []string{
				speechtest.Tokens(true, true,
					speechtest.Token{Text: "We ship on Friday.", Start: 0, End: 400, Speaker: "1", Status: "original"}),
				speechtest.Tokens(true, false,
					speechtest.Token{Text: "Ta giao thứ Sáu.", Speaker: "1", Status: "translation"}),
			}, false
		},
		End: func(int, map[string]any) []string {
			return []string{speechtest.Tokens(true, false,
				speechtest.Token{Text: "Agreed.", Start: 420, End: 480, Speaker: "1", Status: "original"},
				speechtest.Token{Text: "Đồng ý.", Speaker: "1", Status: "translation"})}
		},
	}
}

// record records half a second of a meeting's microphone from an offset and ends the track.
func record(t *testing.T, w *world, id string, offset time.Duration) *told {
	t.Helper()

	k := &told{}
	track, err := w.svc.OpenTrack(t.Context(), id, meetingstore.TrackMic, offset, k.listener())
	require.NoError(t, err)
	require.NoError(t, track.Append(pcm(500*time.Millisecond, 0)))
	require.Eventually(t, func() bool { return k.count() == 1 }, 5*time.Second, 5*time.Millisecond)
	track.Finish(t.Context())

	return k
}

// Scenario: a meeting to be translated into Vietnamese. Each line keeps its translation in its own column, the one
// that came late too, and the resumed recording goes on translating. The notes are asked with the words said and none of
// the translation; deleting the meeting deletes its translations.
func TestALiveMeetingKeepsItsTranslation(t *testing.T) {
	t.Parallel()

	fake := translatingSoniox()
	w := liveWorld(t, fake)
	ctx := t.Context()

	m, err := w.svc.StartLive(ctx, meetings.LiveStart{Kind: meetingstore.InPerson, TranslateTo: "vi"})
	require.NoError(t, err)
	assert.Equal(t, "vi", m.TranslateTo)

	record(t, w, m.ID, 0)
	record(t, w, m.ID, time.Second)

	lines, err := w.store.Lines(ctx, m.ID)
	require.NoError(t, err)

	got := make([]string, 0, len(lines))
	for _, l := range lines {
		got = append(got, l.Text+" | "+l.Translation)
	}

	assert.Equal(t, []string{
		"We ship on Friday. | Ta giao thứ Sáu.", "Agreed. | Đồng ý.",
		"We ship on Friday. | Ta giao thứ Sáu.", "Agreed. | Đồng ý.",
	}, got)

	for _, s := range fake.Streams() {
		assert.Equal(t, map[string]any{"type": "one_way", "target_language": "vi"}, s.Start["translation"])
	}

	list, err := w.svc.List(ctx, "", 10)
	require.NoError(t, err)
	assert.Equal(t, "vi", list[0].TranslateTo)

	_, err = w.svc.End(ctx, m.ID)
	require.NoError(t, err)

	running, cancel := context.WithCancel(ctx)
	defer cancel()

	go w.svc.Run(running)

	asked := func() []string {
		w.model.mu.Lock()
		defer w.model.mu.Unlock()

		return append([]string(nil), w.model.asked...)
	}

	require.Eventually(t, func() bool { return len(asked()) > 0 }, 10*time.Second, 20*time.Millisecond)
	assert.Contains(t, asked()[0], "We ship on Friday.")
	assert.NotContains(t, asked()[0], "Ta giao")
	assert.NotContains(t, asked()[0], "Đồng ý")
	cancel()

	require.NoError(t, w.svc.Delete(ctx, m.ID))

	assert.Zero(t, w.count(t, "SELECT count(*) FROM meeting_lines"), "the translations go with their lines")
}

// Scenario: a translation that cannot be kept is lost alone, whether it came with its line or after it: the lines are
// kept, the track goes on, and the meeting ends as it would.
func TestATranslationThatCannotBeKeptStopsNothing(t *testing.T) {
	t.Parallel()

	w := liveWorld(t, translatingSoniox())
	ctx := t.Context()

	for _, event := range []string{"INSERT", "UPDATE"} {
		w.exec(t, `CREATE TRIGGER no_translation_`+event+` BEFORE `+event+` ON meeting_lines WHEN NEW.translation <> ''
			BEGIN SELECT RAISE(ABORT, 'no translation is kept'); END`)
	}

	m, err := w.svc.StartLive(ctx, meetings.LiveStart{Kind: meetingstore.InPerson, TranslateTo: "vi"})
	require.NoError(t, err)

	k := record(t, w, m.ID, 0)
	assert.Empty(t, k.failed)

	lines, err := w.store.Lines(ctx, m.ID)
	require.NoError(t, err)
	require.Len(t, lines, 2)

	for i, text := range []string{"We ship on Friday.", "Agreed."} {
		assert.Equal(t, text, lines[i].Text)
		assert.Empty(t, lines[i].Translation)
		assert.Equal(t, text, k.lines[i].Text)
		assert.Empty(t, k.lines[i].Translation, "the page shows what is kept")
	}

	ended, err := w.svc.End(ctx, m.ID)
	require.NoError(t, err)
	assert.Equal(t, meetingstore.Transcribed, ended.State)
	assert.Equal(t, meetingstore.NotesWriting, ended.Notes.State)
}

// Scenario: the microphone's line cannot be kept, and the tab's takes the number it would have had before the
// microphone's translation comes: the translation is put under no other line.
func TestATranslationOfALineNotKeptGoesToNoOther(t *testing.T) {
	t.Parallel()

	fake := &speechtest.Realtime{
		Answer: func(_ int, _ map[string]any, received int) ([]string, bool) {
			if received != speech.LiveBytesPerSecond/2 {
				return nil, false
			}

			return []string{
				speechtest.Tokens(false, false, speechtest.Token{Text: "Yes", End: 400, Speaker: "1", Status: "original"}),
				speechtest.Tokens(true, true, speechtest.Token{Text: "Yes.", End: 400, Speaker: "1", Status: "original"}),
				speechtest.Tokens(true, false, speechtest.Token{Text: "Có.", Speaker: "1", Status: "translation"}),
			}, false
		},
	}
	w := liveWorld(t, fake)
	ctx := t.Context()

	w.exec(t, `CREATE TRIGGER no_mic_line BEFORE INSERT ON meeting_lines WHEN NEW.track = 'mic'
		BEGIN SELECT RAISE(ABORT, 'no line of the microphone is kept'); END`)

	m, err := w.svc.StartLive(ctx, meetings.LiveStart{Kind: meetingstore.Online, TranslateTo: "vi"})
	require.NoError(t, err)

	k := &told{}
	l := k.listener()
	previews := 0
	l.Preview = func(string, string, string) {
		previews++

		switch previews {
		case 1:
			// Everything the stream says is read before its line is refused.
			assert.Eventually(t, func() bool { return fake.Streams()[0].Closed }, 10*time.Second, 5*time.Millisecond)
		case 2:
			_, err := w.store.AppendLine(ctx, m.ID, meetingstore.TrackTab, meetingstore.HeardLine{Text: "No."})
			assert.NoError(t, err)
		}
	}

	track, err := w.svc.OpenTrack(ctx, m.ID, meetingstore.TrackMic, 0, l)
	require.NoError(t, err)
	require.NoError(t, track.Append(pcm(500*time.Millisecond, 0)))
	track.Finish(ctx)

	lines, err := w.store.Lines(ctx, m.ID)
	require.NoError(t, err)
	require.Len(t, lines, 1)
	assert.Equal(t, "No.", lines[0].Text)
	assert.Empty(t, lines[0].Translation)
}

// Scenario: ElevenLabs hears a meeting to be translated: the socket is told it does not translate, and the line is
// kept without a translation.
func TestALiveMeetingElevenLabsHearsIsNotTranslated(t *testing.T) {
	t.Parallel()

	elevenLabs := &speechtest.ElevenLabsRealtime{
		Answer: func(_ int, _ url.Values, received int) ([]string, bool) {
			if received == speech.LiveBytesPerSecond/2 {
				return speechtest.Messages(speechtest.Committed(speechtest.Word{Text: "Hello.", Start: 0, End: 0.4})),
					false
			}

			return nil, false
		},
	}
	w := newWorld(t)
	w.speech = speech.New(speech.Config{
		Keys: func(context.Context) ([]speech.Key, error) {
			return []speech.Key{{Provider: speech.ProviderElevenLabs, Name: "speech-elevenlabs", Value: "xi"}}, nil
		},
		ElevenLabsRealtimeURL: elevenLabs.Serve(t),
	})
	w.svc = w.service(t)
	ctx := t.Context()

	m, err := w.svc.StartLive(ctx, meetings.LiveStart{Kind: meetingstore.InPerson, TranslateTo: "vi"})
	require.NoError(t, err)

	k := &told{}
	told := make(chan string, 4)
	l := k.listener()
	l.Translates = func(provider string, translates bool) {
		if translates {
			provider += " translates"
		}

		told <- provider
	}

	track, err := w.svc.OpenTrack(ctx, m.ID, meetingstore.TrackMic, 0, l)
	require.NoError(t, err)
	require.NoError(t, track.Append(pcm(500*time.Millisecond, 0)))
	require.Eventually(t, func() bool { return k.count() == 1 }, 5*time.Second, 5*time.Millisecond)
	track.Close(ctx)

	require.Len(t, told, 1)
	assert.Equal(t, "elevenlabs", <-told)
	assert.Empty(t, k.lines[0].Translation)
}
