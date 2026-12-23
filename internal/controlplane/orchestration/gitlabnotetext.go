package orchestration

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// A reviewer's text goes to people who never asked for it, under the account whose token posts it. So on GitLab an
// @mention in it must notify nobody, a line that starts with / must run no quick action, and no HTML in it may hide
// text or forge our marker. pr-agent neutralizes mentions outside code with a zero-width space
// (pr_agent/algo/mentions/neutralize.py:41, b35091629675); omnigent holds a text back when any line starts with /
// after its indentation (omnigent/policies/builtins/gitlab.py:366, 8154ff57cc09). GitLab itself takes a quick action
// at the raw start of a paragraph's line, outside code (gitlabhq lib/gitlab/quick_actions/extractor.rb,
// d7b9a6176ab4).
//
// What is code is decided so that GitLab cannot decide otherwise: a code span opens and closes on one line, a
// backtick without its pair is escaped, a fence is written again and always closed, and a | outside code is escaped,
// as a table's cells split a code span.

const zeroWidthSpace = "\u200b"

var (
	noteFence = regexp.MustCompile("^(`{3,}|~{3,})[ \t]*([^`]*)$")
	// noteFenceLanguage is what is kept of a fence's info string.
	noteFenceLanguage = regexp.MustCompile(`^[A-Za-z0-9_+#.-]{1,20}`)
	// noteBlockStart is what may stand before a line's text: quotes, list items and task boxes.
	noteBlockStart = regexp.MustCompile(`^(?:[ \t]*(?:>|[-*+]|[0-9]{1,9}[.)]|\[[ xX]\]))*[ \t]*`)
	// noteID is an id of ours, with the word before it: a Task's, or the long ones of a worktree's path.
	noteID = regexp.MustCompile(`(?:\b(?:Task|Run|Dispatch) )?(?:\btsk_[0-9a-z]+|\b(?:run|dsp|cnv|cht)_[0-9a-z]{20,})\b`)
)

// noteText is a reviewer's text for a note: masked, without our ids, cut to about n bytes and neutralized, each line
// after the first indented by indent, to stay inside a list item. The secrets go before the cut, which could leave
// a piece of one; the neutralizing after it, as a cut can take away the backtick that closed a code span.
func noteText(mask func(string) string, text string, n int, indent string) string {
	text = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\x00", "").Replace(text)
	text = noteID.ReplaceAllString(mask(text), "(internal id)")
	text = strings.TrimSpace(text)

	if len(text) > n {
		text = text[:n]
		for !utf8.ValidString(text) {
			text = text[:len(text)-1]
		}

		text = strings.TrimSpace(text) + "…"
	}

	var (
		out   []string
		fence string
	)

	for i, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)

		switch m := noteFence.FindStringSubmatch(trimmed); {
		case fence != "":
			// CommonMark: a fence closes with at least as many of its own characters and nothing else.
			if len(trimmed) >= len(fence) && strings.Trim(trimmed, fence[:1]) == "" {
				line, fence = fence, ""
			} else {
				line = unmarkComments(line)
			}
		case m != nil && i > 0:
			fence = m[1]
			line = fence + noteFenceLanguage.FindString(m[2])
		default:
			line = safeLine(trimmed)
		}

		if i > 0 && line != "" {
			line = indent + line
		}

		out = append(out, line)
	}

	if fence != "" {
		out = append(out, indent+fence)
	}

	return strings.Join(out, "\n")
}

// noteLine is noteText on one line. The secrets go before the line is made too, as one may hold a line's end or two
// spaces.
func noteLine(mask func(string) string, text string, n int, indent string) string {
	return noteText(mask, cutLine(mask(text), maxFindingBytes), n, indent)
}

// safeLine neutralizes a line outside a fence.
func safeLine(line string) string {
	var b strings.Builder

	start := noteBlockStart.FindString(line)
	b.WriteString(start)

	line = line[len(start):]
	if strings.HasPrefix(line, "/") {
		b.WriteString(`\`)
	}

	for i := 0; i < len(line); {
		switch c := line[i]; c {
		case '\\':
			// An escaped backtick or backslash stays escaped; before anything else the backslash is only text.
			if i+1 < len(line) && (line[i+1] == '`' || line[i+1] == '\\') {
				b.WriteString(line[i : i+2])
				i += 2

				continue
			}

			b.WriteString(`\\`)
		case '`':
			run := backticks(line[i:])

			if end := closingBackticks(line[i+run:], run); end >= 0 {
				b.WriteString(unmarkComments(line[i : i+run+end+run]))
				i += run + end + run
			} else {
				b.WriteString(strings.Repeat("\\`", run))
				i += run
			}

			continue
		case '@':
			b.WriteString("@" + zeroWidthSpace)
		case '<':
			b.WriteString("&lt;")
		case '&':
			// &#64; and &commat; are an @ too.
			b.WriteString("&amp;")
		case '|':
			b.WriteString(`\|`)
		default:
			b.WriteByte(c)
		}

		i++
	}

	return b.String()
}

// unmarkComments keeps code as it reads while no HTML comment's opening is in it.
func unmarkComments(code string) string {
	return strings.ReplaceAll(code, "<!--", "<"+zeroWidthSpace+"!--")
}

func backticks(s string) int {
	return len(s) - len(strings.TrimLeft(s, "`"))
}

// closingBackticks is where the run of exactly n backticks that closes a code span starts in s, or -1.
func closingBackticks(s string, n int) int {
	for i := 0; i < len(s); {
		if s[i] != '`' {
			i++

			continue
		}

		run := backticks(s[i:])
		if run == n {
			return i
		}

		i += run
	}

	return -1
}
