package reviewer

import (
	"regexp"
	"slices"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

var (
	headingRE = regexp.MustCompile(`^\s*(#+)\s*(.*)$`)
	boldRE    = regexp.MustCompile(`^\s*\*\*([^*]+)\*\*:?\s*$`)
	fieldRE   = regexp.MustCompile(`(?i)^\**(blocking findings?|findings?|non-blocking findings?|follow-?\s?ups?|` +
		`execution|commands(?: run)?|checks run|earlier findings)\**:\**\s*(.*)$`)
	fenceRE = regexp.MustCompile("^\\s*(?:```|~~~)")

	findingsRE  = regexp.MustCompile(`(?i)^(blocking|findings?\b)`)
	executionRE = regexp.MustCompile(`(?i)^(execution|commands|checks run)`)
	followUpsRE = regexp.MustCompile(`(?i)^(non-?blocking|follow-?\s?ups?|earlier findings)`)

	itemRE  = regexp.MustCompile(`^(?:[-*+]|[0-9]+[.)])\s`)
	blockRE = regexp.MustCompile(`^[^\pL\pN]*(?:[0-9]+[.)][^\pL\pN]*)?P[01]\b`)
	minorRE = regexp.MustCompile(`^[^\pL\pN]*(?:[0-9]+[.)][^\pL\pN]*)?P[23]\b`)
	anyRE   = regexp.MustCompile(`(?m)^[^\pL\pN]*(?:[0-9]+[.)][^\pL\pN]*)?P[01]\b`)
)

// belowHeadings is the level of a bold line or a field: Markdown's headings go to 6.
const belowHeadings = 7

// blockingFindings is the part of a review summary where the defect it blocks for must be named: its findings, without
// the commands it ran, its follow-ups, the findings it gave P2 or P3 and its evidence reminder. A summary with no part
// named findings is read by its P0 and P1 items, wherever they stand, or without any whole but for those parts.
func blockingFindings(summary string) string {
	lines := strings.Split(orchestration.WithoutEvidenceReminder(summary), "\n")
	parts := partsOf(lines)

	in := func(want ...part) string {
		var out []string

		for i, p := range parts {
			if slices.Contains(want, p) {
				out = append(out, lines[i])
			}
		}

		return strings.Join(out, "\n")
	}

	if slices.Contains(parts, partFindings) {
		return withoutMinor(in(partFindings), true)
	}

	if all := in(partNone, partExecution); anyRE.MatchString(all) {
		return withoutMinor(all, false)
	}

	return withoutMinor(in(partNone), true)
}

// reported is what a review summary says of the change: all but the commands it ran and its evidence reminder.
func reported(summary string) string {
	lines := strings.Split(orchestration.WithoutEvidenceReminder(summary), "\n")

	var out []string

	for i, p := range partsOf(lines) {
		if p != partExecution {
			out = append(out, lines[i])
		}
	}

	return strings.Join(out, "\n")
}

// part is the part of a summary a line stands in.
type part int

const (
	partNone part = iota
	partFindings
	partExecution
	partFollowUps // also the earlier findings, which a first review has none of
)

func partsOf(lines []string) []part {
	var (
		out   = make([]part, len(lines))
		now   part
		level int
		code  bool
	)

	for i, line := range lines {
		if fenceRE.MatchString(line) {
			code = !code
		}

		if !code {
			if l, name := startOf(line); l > 0 {
				switch {
				case executionRE.MatchString(name):
					now, level = partExecution, l
				case followUpsRE.MatchString(name):
					now, level = partFollowUps, l
				case findingsRE.MatchString(name):
					now, level = partFindings, l
				case now == partFindings && (blockRE.MatchString(name) || minorRE.MatchString(name)):
					// a finding with a heading of its own, however deep
				case l <= level:
					now, level = partNone, l
				}
			}
		}

		out[i] = now
	}

	return out
}

// startOf is the level and the name of a line that starts a part of the summary: a heading, a bold line or a known
// field; 0 for any other.
func startOf(line string) (int, string) {
	if m := headingRE.FindStringSubmatch(line); m != nil {
		return len(m[1]), strings.Trim(m[2], "*: ")
	}

	if m := boldRE.FindStringSubmatch(line); m != nil {
		return belowHeadings, m[1]
	}

	if m := fieldRE.FindStringSubmatch(line); m != nil {
		return belowHeadings, m[1]
	}

	return 0, ""
}

// findingsValue is what a findings field says on its own line, also in a heading or a bold line ("Findings: P2 a
// name"); "" for any other line.
func findingsValue(line string) string {
	if _, name := startOf(line); headingRE.MatchString(line) || boldRE.MatchString(line) {
		line = name
	}

	if m := fieldRE.FindStringSubmatch(line); m != nil && findingsRE.MatchString(m[1]) {
		return strings.TrimSpace(m[2])
	}

	return ""
}

// withoutMinor leaves out what stands under a P2 or P3, from its item or heading to the next one. blocks says what a
// line before any priority is.
func withoutMinor(text string, blocks bool) string {
	var (
		out     []string
		keep    = blocks
		heading bool // a heading gave the priority: the items below it have none of their own
		code    bool
	)

	for line := range strings.SplitSeq(text, "\n") {
		if fenceRE.MatchString(line) {
			code = !code
		}

		if !code {
			level, name := startOf(line)
			value := findingsValue(line)

			switch {
			case value != "":
				// the field's own finding, on its line: the items below it have their own priority
				keep, heading = blockRE.MatchString(value) || blocks && !minorRE.MatchString(value), false
			case minorRE.MatchString(line) || minorRE.MatchString(name):
				keep, heading = false, level > 0
			case blockRE.MatchString(line) || blockRE.MatchString(name):
				keep, heading = true, level > 0
			case level > 0:
				keep, heading = blocks, false
			case itemRE.MatchString(line) && !heading && blocks:
				keep = true
			}
		}

		if keep {
			out = append(out, line)
		}
	}

	return strings.Join(out, "\n")
}
