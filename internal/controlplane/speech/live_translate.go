package speech

import (
	"slices"
	"strings"
	"time"
)

// The translation of a live track beside its words (issue #3006). Soniox gives a translated token no times and no
// word it belongs to, only that it comes after the words it translates and in their order
// (https://soniox.com/docs/translation/stt-translation/rt-translation), so which line it is of is kept here, apart
// from the lines themselves: LiveKit gathers the two apart too (livekit-plugins-soniox stt.py).
//
//   - a stretch of translation between two words of the original is of one line: the oldest whose words are not
//     translated yet, of the speaker the token names;
//   - it goes on being that line's when the line closes, since the end of a segment does not wait for it;
//   - a replay is translated again: a line heard again whole takes the new translation in place of the old, one heard
//     again in part keeps what it had, and one the break cut in two has the whole sentence's under its second part.

// The translation_status of a token of Soniox's.
const (
	statusOriginal    = "original"
	statusTranslation = "translation"
)

// translatedLine is a line and its translation so far.
type translatedLine struct {
	// n is which segment given it is, from 1; 0 for the one being built, or for words heard again of no line known.
	n          int
	speaker    string
	start, end time.Duration
	text, told string
	// awaits: words of it were heard whose translation has not begun.
	awaits bool
	// met: this stream has said it, or heard it again, so the two below are settled.
	met bool
	// again: its translation comes a second time, in place of text; partly: only of its end, so it is dropped.
	again, partly bool
}

// translations keeps the lines of a track that is translated.
type translations struct {
	lines []translatedLine
	// given counts the segments given; open says the last line is the one being built.
	given int
	open  bool
	// run is the line the translation coming now is of, -1 for none; replayed the one the words before were heard
	// again of, -1 for none.
	run, replayed int
}

func newTranslations() *translations { return &translations{run: -1, replayed: -1} }

// said puts words into the line being built: their translation is to come, unless they are not translated.
func (t *translations) said(speaker string, start time.Duration, status string) {
	t.run = -1

	if t.replayed >= 0 {
		if l := &t.lines[t.replayed]; l.speaker == "" || l.speaker == speaker {
			// They go on from words heard again, without an end between: one translation comes of both, for the new line,
			// which would have none otherwise.
			l.awaits = false
		}
	}

	t.replayed = -1

	if !t.open {
		t.add(translatedLine{speaker: speaker, start: start, met: true})
		t.open = true
	}

	if status == statusOriginal {
		t.lines[len(t.lines)-1].awaits = true
	}
}

// heardAgain says words were heard that a line given holds already: the one they share the most time with, as lines
// that follow each other touch. began is where the new stream's audio starts, so a line that starts after it is heard
// again whole; speaker is the new stream's name for the voice, which its translation will carry.
func (t *translations) heardAgain(speaker string, start, end, began time.Duration, status string) {
	t.run = -1

	if status != statusOriginal {
		return
	}

	at, most := -1, time.Duration(-1)

	for i, l := range t.lines {
		if shared := min(end, l.end) - max(start, l.start); l.n > 0 && shared > most {
			at, most = i, shared
		}
	}

	if r := t.replayed; at < 0 && r >= 0 && t.lines[r].n == 0 && t.lines[r].speaker == speaker {
		// They go on from such words, whose one translation is of them all.
		at = r
	}

	if at < 0 {
		// Of a line this stream did not give: its translation is no other line's.
		if t.open {
			return
		}

		t.add(translatedLine{start: start, end: end, met: true, partly: true})
		at = len(t.lines) - 1
	}

	l := &t.lines[at]
	if !l.met {
		l.met = true
		l.again = l.start >= began
		l.partly = !l.again && l.text != ""
	}

	if !l.awaits {
		l.awaits = true
		l.speaker = speaker
	}

	t.replayed = at
}

// ended says the provider ended a stretch: the words after it do not go on from the ones before.
func (t *translations) ended() { t.replayed = -1 }

// drop forgets the line being built, which held no word.
func (t *translations) drop() {
	if !t.open {
		return
	}

	t.open = false
	t.lines = t.lines[:len(t.lines)-1]
	t.run = min(t.run, len(t.lines)-1)
}

// close gives the line being built its number, and returns its translation so far.
func (t *translations) close(speaker string, start, end time.Duration) string {
	if !t.open {
		t.add(translatedLine{speaker: speaker, start: start, met: true})
	}

	t.open = false
	t.given++

	l := &t.lines[len(t.lines)-1]
	l.n, l.end, l.told = t.given, end, l.text

	return strings.TrimSpace(l.text)
}

// translated puts translated text on the line it is of; speaker is the one the token names, if any.
func (t *translations) translated(text, speaker string) {
	if t.run < 0 || speaker != "" && t.lines[t.run].speaker != speaker {
		t.run = t.lineFor(speaker)
		if t.run < 0 {
			return
		}

		for i := range t.run + 1 {
			if speaker == "" || t.lines[i].speaker == speaker {
				t.lines[i].awaits = false
			}
		}

		if l := &t.lines[t.run]; l.again {
			l.again, l.text = false, ""
		}
	}

	if l := &t.lines[t.run]; !l.partly {
		l.text += text
	}
}

// lineFor is the oldest line that awaits its translation, else the last one, of the speaker named.
func (t *translations) lineFor(speaker string) int {
	last := -1

	for i, l := range t.lines {
		if speaker != "" && l.speaker != "" && l.speaker != speaker {
			continue
		}

		if l.awaits {
			return i
		}

		last = i
	}

	return last
}

// late returns the lines given whose translation grew since it was last told.
func (t *translations) late() []translatedLine {
	var out []translatedLine

	for i := range t.lines {
		l := &t.lines[i]
		if l.n > 0 && l.text != l.told {
			l.told = l.text
			out = append(out, *l)
		}
	}

	return out
}

// broken says the stream ended: nothing more comes for what it heard.
func (t *translations) broken() {
	t.run, t.replayed = -1, -1

	for i := range t.lines {
		l := &t.lines[i]
		l.awaits, l.met, l.again, l.partly = false, false, false, false
	}
}

// preview is the translation of the line being said once the tokens not yet final are put in.
func (t *translations) preview(pending []liveToken) string {
	p := *t
	p.lines = slices.Clone(t.lines)

	for _, tok := range pending {
		if tok.Status == statusTranslation {
			p.translated(tok.Text, speakerOf(tok.Speaker))
		} else {
			p.said(cmpOr(speakerOf(tok.Speaker), "1"), 0, tok.Status)
		}
	}

	if !p.open {
		return ""
	}

	return strings.TrimSpace(p.lines[len(p.lines)-1].text)
}

func (t *translations) add(l translatedLine) {
	t.lines = append(t.lines, l)
}
