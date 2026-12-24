package coordinator

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// A Bot ends a turn that needs nothing from a person with the marker alone, and the server holds it back from the
// chat and every Channel (issue #2675). What counts as the marker is Orca's (src/shared/bot-quiet-result.ts
// isQuietBotResult, stripQuietBotMarker): alone on its line, with Markdown around it or a few characters a model
// fuses onto it, or ending a sentence; inside a sentence it is a word like any other (Hermes
// gateway/response_filters.py strip_trailing_silence_marker). The text is held while it may still become the marker
// (Hermes SilenceMarkerStreamHold).

// QuietMarker is the reply of a turn that says nothing.
const QuietMarker = "NO_REPLY"

const (
	dressing = "`*_"
	// markerTail is what may follow the marker on its own: dressing, punctuation, or one short glued token
	// (`NO_REPLYgm`); a leading _ makes it an identifier.
	markerTail = "(?:[`*_.!]*|[^\\s_]\\S{0,15})"
)

var (
	markerLine = regexp.MustCompile("^[`*_]*" + QuietMarker + markerTail + "$")
	// leadingInline is a reply that opens with the marker and goes on: Orca's INLINE_MARKER_START, and the marker in
	// Markdown that closes around it alone.
	leadingInline = regexp.MustCompile("^(?:" + QuietMarker + markerTail + "|[`*_]+" + QuietMarker + "[`*_.!]+)[ \\t]+")
)

func isMarkerLine(line string) bool { return markerLine.MatchString(strings.TrimSpace(line)) }

// isGrowingMarker says a line still being written may become the marker's own.
func isGrowingMarker(line string) bool {
	words := strings.TrimSpace(line)
	if words == "" {
		return false
	}

	bare := strings.TrimLeft(words, dressing)

	return strings.HasPrefix(QuietMarker, bare) || isMarkerLine(bare)
}

// isQuiet says the whole text is the marker.
func isQuiet(text string) bool {
	quiet := false

	for line := range strings.SplitSeq(text, "\n") {
		switch {
		case strings.TrimSpace(line) == "":
		case isMarkerLine(line):
			quiet = true
		default:
			return false
		}
	}

	return quiet
}

// StripQuiet is what a reply delivers: "" for the marker alone, the words without a marker before or after them,
// and any other text as it is.
func StripQuiet(text string) string {
	if !strings.Contains(text, QuietMarker) {
		return text
	}

	if isQuiet(text) {
		return ""
	}

	out := withoutTrailingMarker(withoutLeadingMarker(text))
	if isQuiet(out) {
		return ""
	}

	return out
}

func withoutLeadingMarker(text string) string {
	rest, cut := strings.TrimLeftFunc(text, unicode.IsSpace), false

	for {
		line, after, found := strings.Cut(rest, "\n")
		if !found || !isMarkerLine(line) {
			break
		}

		rest, cut = strings.TrimLeftFunc(after, unicode.IsSpace), true
	}

	if m := leadingInline.FindString(rest); m != "" && !goesOn(rest[len(m):]) {
		rest, cut = rest[len(m):], true
	}

	if !cut {
		return text
	}

	return rest
}

// goesOn says the words after a leading marker continue its sentence ("NO_REPLY tells the Bot…"): the marker is its
// subject. No reference tells the two apart; a new sentence starts with no lower-case letter.
func goesOn(rest string) bool {
	first, _ := utf8.DecodeRuneInString(strings.TrimLeft(rest, dressing))

	return unicode.IsLower(first)
}

func withoutTrailingMarker(text string) string {
	rest, cut := strings.TrimRightFunc(text, unicode.IsSpace), false

	for {
		at := strings.LastIndexByte(rest, '\n')
		if !isMarkerLine(rest[at+1:]) {
			break
		}

		rest, cut = strings.TrimRightFunc(rest[:max(at, 0)], unicode.IsSpace), true
	}

	if end, ok := sentenceCut(rest, func(token string) bool { return markerLine.MatchString(token) }); ok {
		rest, cut = rest[:end], true
	}

	if !cut {
		return text
	}

	return rest
}

// sentenceCut finds a marker that follows the sentence ending the text's last line ("Done. NO_REPLY",
// "Done.NO_REPLY") and returns where the sentence ends. Glued to a path, an identifier or inline code it is part of
// that word (Orca bot-quiet-inline-marker.ts trailingInlineMarkerCut).
func sentenceCut(text string, isMarker func(string) bool) (int, bool) {
	start := strings.LastIndexByte(text, '\n') + 1
	line := text[start:]

	for i := len(line) - 1; i >= 0; i-- {
		if !strings.ContainsRune(".!?", rune(line[i])) {
			continue
		}

		token := strings.TrimLeft(line[i+1:], " \t")
		if strings.ContainsAny(token, " \t") || !strings.HasPrefix(strings.TrimLeft(token, dressing), "N") ||
			!isMarker(token) || strings.Count(line[:i], "`")%2 != 0 {
			continue
		}

		if len(token) == len(line[i+1:]) {
			word := line[strings.LastIndexAny(line[:i], " \t")+1 : i]
			if word == "" || strings.ContainsAny(word, "/:\\_$@<>{}.") {
				continue
			}
		}

		return start + i + 1, true
	}

	return 0, false
}

// quietStream holds back, of a reply as it is written, what may still become the marker.
type quietStream struct{ text, sent string }

// Write takes a piece of the reply and returns what can be shown now.
func (s *quietStream) Write(delta string) string {
	s.text += delta

	return s.release(shownSoFar(s.text))
}

// Flush returns what was held back of the finished reply.
func (s *quietStream) Flush() string { return s.release(StripQuiet(s.text)) }

func (s *quietStream) release(shown string) string {
	out, ok := strings.CutPrefix(shown, s.sent)
	if !ok {
		return ""
	}

	s.sent = shown

	return out
}

// shownSoFar is what of an unfinished reply no marker can take back.
func shownSoFar(text string) string {
	// The whole of it may still be the marker.
	at := strings.LastIndexByte(text, '\n')
	if head, last := text[:max(at, 0)], text[at+1:]; (strings.TrimSpace(head) == "" || isQuiet(head)) &&
		(strings.TrimSpace(last) == "" || isGrowingMarker(last)) {
		return ""
	}

	out := strings.TrimRightFunc(StripQuiet(text), unicode.IsSpace)

	// The last line may be a marker's own, also when it is all that is left after one was stripped.
	if at := strings.LastIndexByte(out, '\n'); isGrowingMarker(out[at+1:]) {
		out = out[:max(at, 0)]
	} else if end, ok := sentenceCut(out, isGrowingMarker); ok {
		out = out[:end]
	}

	return strings.TrimRightFunc(out, unicode.IsSpace)
}

// QuietReply says a kept message is the record of a reply that was the marker alone: it has no words, and an empty
// text part where they would be, so that a reader that waits for the turn's reply sees it ended.
func QuietReply(text string, parts json.RawMessage) bool {
	if text != "" || len(parts) == 0 {
		return false
	}

	var kept []Part
	if json.Unmarshal(parts, &kept) != nil {
		return false
	}

	for _, p := range kept {
		if p.Type == "text" && p.Text == "" {
			return true
		}
	}

	return false
}
