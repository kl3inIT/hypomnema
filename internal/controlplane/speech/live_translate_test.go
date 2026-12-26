package speech_test

import (
	"encoding/json"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/speech"
	"github.com/kl3inIT/hypomnema/internal/controlplane/speech/speechtest"
)

// A translation under each live line (issue #3006, item 1), at Soniox's protocol: its tokens carry a
// translation_status, a translated one has no times and comes after the words it translates
// (https://soniox.com/docs/translation/stt-translation/rt-translation).

// translated keeps what a stream that translates told its listener.
type translated struct {
	voices

	tmu      sync.Mutex
	late     map[int]string
	previews []string
	who      []string
}

func (h *translated) listener() speech.LiveListener {
	l := h.voices.listener()
	preview := l.Preview
	l.Preview = func(speaker, text, translation string) {
		preview(speaker, text, translation)

		h.tmu.Lock()
		defer h.tmu.Unlock()

		h.previews = append(h.previews, text+" | "+translation)
	}
	l.Translated = func(n int, text string) {
		h.tmu.Lock()
		defer h.tmu.Unlock()

		if h.late == nil {
			h.late = map[int]string{}
		}

		h.late[n] = text
	}
	l.Translates = func(provider string, translates bool) {
		h.tmu.Lock()
		defer h.tmu.Unlock()

		if translates {
			provider += " translates"
		}

		h.who = append(h.who, provider)
	}

	return l
}

// lines is each line as the reader ends up with it: "speaker: text | translation".
func (h *translated) lines() []string {
	said := h.said()

	h.tmu.Lock()
	defer h.tmu.Unlock()

	out := make([]string, 0, len(said))

	for i, s := range said {
		translation := s.Translation
		if late, ok := h.late[i+1]; ok {
			translation = late
		}

		out = append(out, s.Speaker+": "+s.Text+" | "+translation)
	}

	return out
}

func (h *translated) previewed() []string {
	h.tmu.Lock()
	defer h.tmu.Unlock()

	return append([]string(nil), h.previews...)
}

func (h *translated) heardBy() []string {
	h.tmu.Lock()
	defer h.tmu.Unlock()

	return append([]string(nil), h.who...)
}

func original(text string, start, end int64, speaker string) speechtest.Token {
	return speechtest.Token{Text: text, Start: start, End: end, Speaker: speaker, Status: "original"}
}

func translation(text, speaker string) speechtest.Token {
	return speechtest.Token{Text: text, Speaker: speaker, Status: "translation"}
}

func final(end bool, tokens ...speechtest.Token) string {
	return speechtest.Tokens(true, end, tokens...)
}

// say answers a stream's nth tenth of a second with the nth message, and drops the stream after the last when told.
func say(messages []string, received int, drop bool) ([]string, bool) {
	n := received/len(tenth()) - 1
	if n < 0 || n >= len(messages) {
		return nil, false
	}

	return messages[n : n+1], drop && n == len(messages)-1
}

func appendTenths(t *testing.T, live *speech.Live, n int) {
	t.Helper()

	for range n {
		require.NoError(t, live.Append(tenth()))
	}
}

// The start asks for one-way translation into the language named, beside everything it asks today.
func TestALiveTranslationIsAskedInTheStart(t *testing.T) {
	t.Parallel()

	fake := &speechtest.Realtime{}
	h := &translated{}

	live, err := liveService(fake.Serve(t), nil).Live(t.Context(),
		speech.LiveRequest{Language: "en", Speakers: true, TranslateTo: "vi", After: -1}, h.listener())
	require.NoError(t, err)
	live.Finish(t.Context())

	got, err := json.Marshal(fake.Streams()[0].Start)
	require.NoError(t, err)
	assert.JSONEq(t, `{"model":"stt-rt-v6","audio_format":"pcm_s16le","sample_rate":24000,"num_channels":1,
		"enable_endpoint_detection":true,"enable_speaker_diarization":true,"language_hints":["en"],
		"language_hints_strict":true,"translation":{"type":"one_way","target_language":"vi"}}`, string(got))
	assert.Equal(t, []string{"soniox translates"}, h.heardBy())
}

// Each translation reaches the line it translates, whenever it comes, and never the words themselves: not their text,
// where a line ends, who said it, nor what a replay is taken for.
func TestATranslationReachesItsOwnLine(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		messages []string
		end      []string
		want     []string
	}{
		{
			name: "it comes in pieces between the words of an open line",
			messages: []string{
				final(false, original("We ship", 0, 300, "1")),
				final(false, translation("Ta giao", "1"), original(" on Friday.", 300, 700, "1")),
				final(false, translation(" thứ Sáu.", "1")),
				final(true),
			},
			want: []string{"1: We ship on Friday. | Ta giao thứ Sáu."},
		},
		{
			name: "it comes after the line was closed, and before the next one's words",
			messages: []string{
				final(true, original("First.", 0, 300, "1")),
				final(false, translation("Thứ", "1")),
				final(false, translation(" nhất.", "1")),
				final(false, original("Second.", 400, 700, "1")),
				final(true, translation("Thứ hai.", "1")),
			},
			want: []string{"1: First. | Thứ nhất.", "1: Second. | Thứ hai."},
		},
		{
			name: "it comes once the next line has begun",
			messages: []string{
				final(true, original("First.", 0, 300, "1")),
				final(false, original("Second", 400, 600, "1")),
				final(false, translation("Thứ nhất.", "1"), original(" one.", 600, 700, "1")),
				final(true, translation("Thứ hai.", "1")),
			},
			want: []string{"1: First. | Thứ nhất.", "1: Second one. | Thứ hai."},
		},
		{
			name: "the speaker changed before either was translated",
			messages: []string{
				final(false, original("Ready?", 0, 300, "1"), original("Yes.", 400, 600, "2")),
				final(false, translation("Xong", "1"), translation(" chưa?", "1"), translation("Rồi.", "2")),
				final(true),
			},
			want: []string{"1: Ready? | Xong chưa?", "2: Yes. | Rồi."},
		},
		{
			name: "the rest of a line's translation comes after another voice spoke",
			messages: []string{
				final(false, original("Ready now?", 0, 300, "1")),
				final(false, translation("Xong", "1"), original("Yes.", 400, 600, "2")),
				final(false, translation(" chưa?", "1"), translation("Rồi.", "2")),
				final(true),
			},
			want: []string{"1: Ready now? | Xong chưa?", "2: Yes. | Rồi."},
		},
		{
			name: "it names no speaker: the oldest line not translated yet",
			messages: []string{
				final(false, original("Ready?", 0, 300, "1"), original("Yes.", 400, 600, "2")),
				final(false, translation("Xong chưa?", "")),
				final(false, original("Good.", 700, 900, "1"), translation("Rồi.", "")),
				final(true, translation("Tốt.", "1")),
			},
			want: []string{"1: Ready? | Xong chưa?", "2: Yes. | Rồi.", "1: Good. | Tốt."},
		},
		{
			name: "words already in the language are not translated, and take no other line's",
			messages: []string{
				final(true, speechtest.Token{Text: "Chào.", Start: 0, End: 300, Speaker: "1", Status: "none"}),
				final(true, original("Hello.", 400, 700, "1")),
				final(false, translation("Xin chào.", "1")),
			},
			want: []string{"1: Chào. | ", "1: Hello. | Xin chào."},
		},
		{
			name:     "the meeting ends with it on its way",
			messages: []string{final(true, original("Bye.", 0, 300, "1"))},
			end: []string{
				final(false, original("Really.", 400, 600, "1")),
				final(false, translation("Tạm biệt.", "1")),
			},
			want: []string{"1: Bye. | Tạm biệt.", "1: Really. | "},
		},
		{
			name: "the provider sends none",
			messages: []string{
				final(true, original("First.", 0, 300, "1")),
				final(true, original("Second.", 400, 700, "2")),
			},
			want: []string{"1: First. | ", "2: Second. | "},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fake := &speechtest.Realtime{
				Answer: func(_ int, _ map[string]any, received int) ([]string, bool) {
					return say(tc.messages, received, false)
				},
				End: func(int, map[string]any) []string { return tc.end },
			}
			h := &translated{}

			live, err := liveService(fake.Serve(t), nil).Live(t.Context(),
				speech.LiveRequest{Speakers: true, TranslateTo: "vi", After: -1}, h.listener())
			require.NoError(t, err)

			appendTenths(t, live, len(tc.messages))
			live.Finish(t.Context())

			assert.Equal(t, tc.want, h.lines())
			assert.Empty(t, h.errors())
		})
	}
}

// The preview shows the translation of the line being said, not yet final too; one of a line already closed is not
// shown under the next.
func TestThePreviewShowsItsTranslation(t *testing.T) {
	t.Parallel()

	fake := &speechtest.Realtime{
		Answer: func(_ int, _ map[string]any, received int) ([]string, bool) {
			return say([]string{
				mergeTokens(t, final(false, original("We ship", 0, 300, "1"), translation("Ta giao", "1")),
					speechtest.Tokens(false, false, original(" today", 300, 500, "1"), translation(" hôm nay", "1"))),
				final(true, original(" today.", 300, 500, "1")),
				mergeTokens(t, speechtest.Tokens(false, false, translation(" hôm", "1"), original("Next", 600, 700, "1"))),
			}, received, false)
		},
	}
	h := &translated{}

	live, err := liveService(fake.Serve(t), nil).Live(t.Context(),
		speech.LiveRequest{Speakers: true, TranslateTo: "vi", After: -1}, h.listener())
	require.NoError(t, err)

	appendTenths(t, live, 3)
	require.Eventually(t, func() bool { return len(h.previewed()) == 3 }, 5*time.Second, 5*time.Millisecond)
	live.Finish(t.Context())

	assert.Equal(t, []string{"We ship today | Ta giao hôm nay", " | ", "Next | "}, h.previewed()[:3])
	assert.Equal(t, []string{"1: We ship today. | Ta giao"}, h.lines(), "what was not final is not kept")
}

// A stream that breaks is replayed its last five seconds, and translates them again: no line gets its translation
// twice, or another's; the words said across the break keep theirs.
func TestATranslationSurvivesAReconnect(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name          string
		tenths        int
		first, second []string
		want          []string
	}{
		{
			name:   "a line translated before the break is translated again whole",
			tenths: 3,
			first:  []string{final(true, original("First.", 0, 200, "1")), final(false, translation("Thứ nhất.", "1"))},
			second: []string{
				final(true, original("First.", 0, 200, "1")),
				final(false, translation("Thứ nhất.", "1"), original("Second.", 210, 300, "1")),
				final(true, translation("Thứ hai.", "1")),
			},
			want: []string{"1: First. | Thứ nhất.", "1: Second. | Thứ hai."},
		},
		{
			name:   "a line not translated before the break is after it",
			tenths: 3,
			first:  []string{final(true, original("First.", 0, 100, "1"))},
			second: []string{
				final(true, original("First.", 0, 100, "1")),
				final(false, original("Second.", 110, 200, "1"), translation("Thứ nhất.", "1")),
				final(true, original(" Yes.", 210, 300, "1"), translation("Thứ hai. Vâng.", "1")),
			},
			want: []string{"1: First. | Thứ nhất.", "1: Second. Yes. | Thứ hai. Vâng."},
		},
		{
			name:   "the break cut the line in two",
			tenths: 3,
			first:  []string{final(false, original("We ship", 0, 100, "1"), translation("Ta giao", "1"))},
			second: []string{
				final(false, original("We ship", 0, 100, "1")),
				final(false, translation("Ta giao", "1"), original(" on Friday.", 110, 200, "1")),
				final(true, translation(" thứ Sáu.", "1")),
			},
			want: []string{"1: We ship | Ta giao", "1: on Friday. | thứ Sáu."},
		},
		{
			name:   "the break cut the line in two, and its translation comes in one piece",
			tenths: 3,
			first:  []string{final(false, original("We ship", 0, 100, "1"))},
			second: []string{
				final(false, original("We ship", 0, 100, "1"), original(" on Friday.", 110, 200, "1")),
				final(true, translation("Ta giao thứ Sáu.", "1")),
			},
			want: []string{"1: We ship | ", "1: on Friday. | Ta giao thứ Sáu."},
		},
		{
			name:   "a line translated again comes in pieces between its words",
			tenths: 3,
			first: []string{
				final(true, original("We ship", 0, 100, "1"), original(" on Friday.", 100, 190, "1")),
				final(false, translation("Ta giao thứ Sáu.", "1")),
			},
			second: []string{
				final(false, original("We ship", 0, 100, "1"), translation("Ta giao", "1")),
				final(true, original(" on Friday.", 100, 190, "1"), translation(" thứ Sáu.", "1")),
			},
			want: []string{"1: We ship on Friday. | Ta giao thứ Sáu."},
		},
		{
			name:   "two voices' lines that touch are both translated again",
			tenths: 3,
			first: []string{
				final(false, original("Yes.", 0, 80, "1"), translation("Có.", "1"),
					original("No.", 80, 180, "2"), translation("Không.", "2")),
				final(true),
			},
			second: []string{
				final(false, original("Yes.", 0, 80, "1"), translation("Có.", "1"),
					original("No.", 80, 180, "2"), translation("Không.", "2")),
				final(true),
			},
			want: []string{"1: Yes. | Có.", "2: No. | Không."},
		},
		{
			name:   "one voice's lines that touch, timed a little apart the second time",
			tenths: 3,
			first: []string{
				final(true, original("Yes.", 0, 80, "1")),
				final(true, translation("Có.", "1"), original("No.", 80, 180, "1"), translation("Không.", "1")),
			},
			second: []string{
				final(true, original("Yes.", 0, 90, "1")),
				final(true, translation("Có.", "1"), original("No.", 70, 180, "1"), translation("Không.", "1")),
			},
			want: []string{"1: Yes. | Có.", "1: No. | Không."},
		},
		{
			name:   "the new stream numbers the voices anew",
			tenths: 61,
			first: append(make([]string, 59), final(true, original("Ready?", 0, 500, "1"), translation("Xong chưa?", "1"),
				original("Yes.", 5000, 5800, "2"), translation("Rồi.", "2"))),
			// The new stream starts at the meeting's first second, and hears the second voice first.
			second: append(make([]string, 50), final(true, original("Yes.", 4000, 4800, "1"), translation("Rồi.", "1"))),
			want:   []string{"1: Ready? | Xong chưa?", "2: Yes. | Rồi."},
		},
		{
			name:   "only the end of a translated line is heard again",
			tenths: 61,
			first: append(make([]string, 59), final(true, original("A long", 0, 500, "1"), original(" line.", 5000, 5800, "1"),
				translation("Một câu dài.", "1"))),
			// The new stream starts at the meeting's first second.
			second: append(make([]string, 50), final(true, original(" line.", 4000, 4800, "1"),
				translation("câu.", "1"), original("Next.", 4900, 5000, "1"), translation("Tiếp.", "1"))),
			want: []string{"1: A long line. | Một câu dài.", "1: Next. | Tiếp."},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fake := &speechtest.Realtime{
				Answer: func(stream int, _ map[string]any, received int) ([]string, bool) {
					messages := tc.first
					if stream == 1 {
						messages = tc.second
					}

					out, drop := say(messages, received, stream == 0)
					if len(out) == 1 && out[0] == "" {
						out = nil
					}

					return out, drop
				},
			}
			h := &translated{}

			live, err := liveService(fake.Serve(t), nil).Live(t.Context(),
				speech.LiveRequest{Speakers: true, TranslateTo: "vi", After: -1}, h.listener())
			require.NoError(t, err)

			appendTenths(t, live, len(tc.first))
			require.Eventually(t, func() bool { return len(fake.Streams()) == 2 }, 5*time.Second, 5*time.Millisecond)
			appendTenths(t, live, tc.tenths-len(tc.first))
			live.Finish(t.Context())

			assert.Equal(t, tc.want, h.lines())
			assert.Empty(t, h.errors())
		})
	}
}

// A resumed recording hears again words kept before it, of a line its stream never gave: the sentence that goes on
// from them has its translation.
func TestATranslationAfterWordsKeptBeforeTheStream(t *testing.T) {
	t.Parallel()

	fake := &speechtest.Realtime{
		Answer: func(_ int, _ map[string]any, received int) ([]string, bool) {
			return say([]string{final(true, original("We", 0, 100, "1"), original(" ship", 100, 200, "1"),
				original(" on Friday.", 200, 300, "1"), translation("Ta giao thứ Sáu.", "1"))}, received, false)
		},
	}
	h := &translated{}

	live, err := liveService(fake.Serve(t), nil).Live(t.Context(),
		speech.LiveRequest{Speakers: true, TranslateTo: "vi", After: 200 * time.Millisecond}, h.listener())
	require.NoError(t, err)
	appendTenths(t, live, 1)
	live.Finish(t.Context())

	assert.Equal(t, []string{"1: on Friday. | Ta giao thứ Sáu."}, h.lines())
}

// With no translation asked, the start is today's and a translation told all the same is no one's business: the
// listener hears of none.
func TestWithoutATranslationNothingIsToldOfOne(t *testing.T) {
	t.Parallel()

	fake := &speechtest.Realtime{
		Answer: func(_ int, _ map[string]any, received int) ([]string, bool) {
			return say([]string{final(true, speechtest.Token{Text: "Hi.", End: 100, Speaker: "1"})}, received, false)
		},
	}
	h := &translated{}

	live, err := liveService(fake.Serve(t), nil).Live(t.Context(),
		speech.LiveRequest{Speakers: true, After: -1}, h.listener())
	require.NoError(t, err)
	appendTenths(t, live, 1)
	live.Finish(t.Context())

	assert.NotContains(t, fake.Streams()[0].Start, "translation")
	assert.Equal(t, []speech.Segment{{End: 100 * time.Millisecond, Text: "Hi.", Speaker: "1"}}, h.said())
	assert.Empty(t, h.heardBy())
	assert.Empty(t, h.late)

	for _, p := range h.previewed() {
		assert.True(t, strings.HasSuffix(p, " | "), p)
	}
}

// ElevenLabs hears the track: it does not translate, which is told, and the lines are kept without. When it breaks and
// Soniox takes over, that is told too, and the lines said from then on are translated.
func TestAProviderThatDoesNotTranslateSaysSo(t *testing.T) {
	t.Parallel()

	second := 10 * len(tenth())
	p := &providers{keys: bothKeys(), settings: elevenLabsFirst()}
	p.elevenLabs = &speechtest.ElevenLabsRealtime{
		Answer: func(stream int, _ url.Values, received int) ([]string, bool) {
			if stream == 0 && received == second {
				return speechtest.Messages(
					speechtest.Committed(speechtest.Word{Text: "Before.", Start: 0.2, End: 0.6}),
					`{"message_type":"quota_exceeded","error":"spent"}`,
				), false
			}

			return nil, false
		},
	}
	p.soniox = &speechtest.Realtime{
		Answer: func(_ int, _ map[string]any, received int) ([]string, bool) {
			if received != 2*second {
				return nil, false
			}

			return []string{
				final(true, original("Before.", 200, 620, "1"), original(" After.", 1500, 1900, "1")),
				final(false, translation("Sau.", "1")),
			}, false
		},
	}
	h := &translated{}

	live, err := p.service(t).Live(t.Context(), speech.LiveRequest{TranslateTo: "vi", After: -1}, h.listener())
	require.NoError(t, err)

	appendTenths(t, live, 10)
	require.Eventually(t, func() bool { return len(p.soniox.Streams()) == 1 }, 5*time.Second, 5*time.Millisecond)
	require.Eventually(t, func() bool { return len(h.lines()) == 1 }, 5*time.Second, 5*time.Millisecond)
	assert.Equal(t, []string{": Before. | "}, h.lines())

	appendTenths(t, live, 10)
	live.Finish(t.Context())

	assert.Equal(t, []string{"elevenlabs", "soniox translates"}, h.heardBy())
	assert.Equal(t, []string{": Before. | ", "1: After. | Sau."}, h.lines())
	assert.Empty(t, h.errors())
}

// Soniox refuses the request with a translation in it: the meeting is heard without one, from its first word, even
// one that ends at once, and says it is not translated.
func TestARefusedTranslationNeverStopsTheHearing(t *testing.T) {
	t.Parallel()

	refused := `{"tokens":[],"error_code":400,"error_type":"invalid_request","error_message":"no such translation"}`
	fake := &speechtest.Realtime{
		Answer: func(_ int, start map[string]any, received int) ([]string, bool) {
			if start["translation"] != nil {
				return []string{refused}, true
			}

			return say([]string{final(true, speechtest.Token{Text: "Hi.", End: 100, Speaker: "1"})}, received, false)
		},
		End: func(_ int, start map[string]any) []string {
			if start["translation"] != nil {
				return []string{refused}
			}

			return []string{final(false, speechtest.Token{Text: "Bye.", Start: 200, End: 300, Speaker: "1"})}
		},
	}
	h := &translated{}

	live, err := liveService(fake.Serve(t), nil).Live(t.Context(),
		speech.LiveRequest{Language: "en", TranslateTo: "vi", After: -1}, h.listener())
	require.NoError(t, err)

	appendTenths(t, live, 3)
	live.Finish(t.Context())

	streams := fake.Streams()
	require.Equal(t, 2, len(streams)) //nolint:testifylint // the streams hold audio
	assert.NotContains(t, streams[1].Start, "translation")
	assert.Equal(t, []any{"en"}, streams[1].Start["language_hints"], "the rest is asked as before")
	assert.Equal(t, []string{"soniox translates", "soniox"}, h.heardBy())
	assert.Equal(t, []string{"1: Hi. | ", "1: Bye. | "}, h.lines())
	assert.Empty(t, h.errors())
}

// The refusal is read only after more audio was sent than a new stream is replayed: the stream without the translation
// still hears all of it, from the first word.
func TestATranslationRefusedLateLosesNoAudio(t *testing.T) {
	t.Parallel()

	const tenths = 60

	fake := &speechtest.Realtime{
		Answer: func(_ int, start map[string]any, received int) ([]string, bool) {
			if start["translation"] != nil {
				if received < tenths*len(tenth()) {
					return nil, false
				}

				return []string{`{"tokens":[],"error_code":400,"error_type":"invalid_request"}`}, true
			}

			return say([]string{final(true, speechtest.Token{Text: "Hi.", End: 100, Speaker: "1"})}, received, false)
		},
	}
	h := &translated{}

	live, err := liveService(fake.Serve(t), nil).Live(t.Context(),
		speech.LiveRequest{TranslateTo: "vi", After: -1}, h.listener())
	require.NoError(t, err)

	appendTenths(t, live, tenths)
	live.Finish(t.Context())

	streams := fake.Streams()
	require.Equal(t, 2, len(streams))                           //nolint:testifylint // the streams hold audio
	assert.Equal(t, tenths*len(tenth()), len(streams[1].Audio)) //nolint:testifylint // audio is not printed
	assert.Equal(t, []speech.Segment{{End: 100 * time.Millisecond, Text: "Hi.", Speaker: "1"}}, h.said())
	assert.Equal(t, tenths*100*time.Millisecond, live.Sent())
	assert.Empty(t, h.errors())
}
