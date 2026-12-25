package orchestration

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// The result of every review of a GitHub pull request goes on the pull request (issue #2262): one summary comment,
// edited in place on each new review, and one line comment per new finding that names a `path:line` (earlier ones
// are followed up in their threads, issue #2503, reviewfindings.go), posted by the control plane from the reviewer
// Task's result, never by the reviewer, which holds no token that writes. As
// ClawSweeper keeps "one marker-backed public review comment per issue or PR, edited in place"
// (docs/pr-review-comments.md) and never gives Codex write credentials during review.

// ReviewSummaryMarker starts the summary comment the control plane keeps on a pull request, by which it finds it
// again to edit it (ClawSweeper's REVIEW_COMMENT_MARKER_PREFIX, src/clawsweeper-policy.ts).
const ReviewSummaryMarker = "<!-- hypomnema-review -->"

// The most of a reviewer's result a summary holds, and of one finding a line comment holds: GitHub takes a comment
// body of 65,536 characters at most.
const (
	maxSummaryBytes = 60000
	maxFindingBytes = 4000
)

// ReviewComments is what the control plane posts on a pull request for a reviewer Task's verdict.
type ReviewComments struct {
	PullRequest string
	Request     githost.Request
	Head        string
	TaskID      string
	Verdict     string
	// Summary is the body of the pull request's one summary comment, starting with ReviewSummaryMarker.
	Summary string
	// Findings are the new findings of this review's latest verdict that name a place in the pull request's files,
	// each a line comment carrying FindingMarker. A P3 is one too: issue #2503's row 5, a P3 in the summary only,
	// was dropped, as the replay of #2492 showed its text lost once the summary is edited by the next round.
	Findings []ReviewFinding
	// Closed are the earlier findings the pull request's reviews said were fixed or withdrawn, up to this one: each
	// thread the App started and only the App wrote in is replied to and resolved, once.
	Closed []ClosedFinding
}

// ReviewFinding is a finding at a line of a file of the pull request's head.
type ReviewFinding struct {
	// ID is the finding's id (FindingMarker) and Priority its P0 to P3, "" when it names none.
	ID       string
	Priority string
	Path     string
	Line     int
	Body     string
}

// reviewCommentsOf is what a reviewer Task's verdict on head posts, with the ledger of the pull request's reviews up
// to and with it.
func reviewCommentsOf(pr string, r githost.Request, head, verdict string, task store.Task, l findingLedger,
) ReviewComments {
	result := strings.TrimSpace(task.Result.String)

	var b strings.Builder

	b.WriteString(ReviewSummaryMarker + "\n")
	b.WriteString("**Hypomnema review** of `" + short(head) + "`: **" + verdict + "**\n\n")
	writeFindingStates(&b, l, task.ID)
	b.WriteString(cutText(result, maxSummaryBytes))
	b.WriteString("\n\n---\n<sub>Reviewed by Hypomnema Task " + task.ID + " at " + head + ". A new push is " +
		"reviewed again and this comment is edited in place. A review is not merge authority.</sub>\n")

	var findings []ReviewFinding

	for _, f := range l.findings {
		if l.newOf(f, task.ID) {
			findings = append(findings, f.ReviewFinding)
		}
	}

	return ReviewComments{
		PullRequest: pr, Request: r, Head: head, TaskID: task.ID, Verdict: verdict, Summary: b.String(),
		Findings: findings, Closed: closedFindings(l),
	}
}

// withAutoMerge puts what was done of a pull request's auto-merge (issue #2510) right under a summary's heading line.
func withAutoMerge(summary, merge string) string {
	if merge == "" {
		return summary
	}

	heading, rest, _ := strings.Cut(summary, "\n\n")

	return heading + "\n\n" + merge + "\n\n" + rest
}

const cutNote = "\n\n(cut here: the rest is in the Task's result)"

// cutText is s cut to at most n bytes, at a rune's edge, saying so.
func cutText(s string, n int) string {
	if len(s) <= n {
		return s
	}

	s = s[:n]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}

	return s + cutNote
}

// findingPlace is a relative file path and a line, as a finding names it: `internal/x/y.go:42`, or a range
// `y.go:42-50`, whose first line it takes.
var findingPlace = regexp.MustCompile(`(?:^|[\s(\x60\[])([A-Za-z0-9_][A-Za-z0-9_.\-/]*\.[A-Za-z0-9]+):([1-9][0-9]*)`)

// listItem is a line that starts an item of a Markdown list: its indentation and its text.
var listItem = regexp.MustCompile(`^(\s*)(?:[-*+]|[0-9]+[.)])\s+(.*)$`)

// reviewFindings are the findings of a review summary that name a place: each list item under a Findings or
// Follow-ups heading or field (the reviewer's summary, deploy/profiles/reviewer.yaml) with its continuation lines,
// anchored at the first `path:line` it names. A summary with no such heading gives each list item that names a
// priority (P0 to P3) and a place.
func reviewFindings(result string) []ReviewFinding {
	items, sectioned := findingItems(result)

	var out []ReviewFinding

	for _, item := range items {
		if f, ok := findingOf(item.text, sectioned); ok && !item.prose {
			out = append(out, f)
		}
	}

	return out
}

// findingItem is a list item where a review's findings are, or a paragraph there that is in no list (prose), which
// GitHub's comments and the ledger leave out.
type findingItem struct {
	text  string
	prose bool
}

// findingItems are the items reviewFindings reads, and whether the summary has a findings heading or field. Its evidence
// reminder has none.
func findingItems(result string) ([]findingItem, bool) {
	lines := strings.Split(WithoutEvidenceReminder(result), "\n")
	sectioned := false

	for _, line := range lines {
		if findingSection(line) == sectionFindings {
			sectioned = true

			break
		}
	}

	var (
		out     []findingItem
		item    []string
		inItem  bool
		prose   bool
		inPlace = !sectioned
	)

	flush := func() {
		if len(item) > 0 {
			out = append(out, findingItem{text: strings.Join(item, "\n"), prose: prose})
		}

		item, inItem, prose = nil, false, false
	}

	for _, line := range lines {
		switch findingSection(line) {
		case sectionFindings:
			flush()

			inPlace = true

			if _, value, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(strings.Trim(value, "* ")) != "" {
				item, inItem = []string{strings.TrimSpace(strings.Trim(value, "* "))}, true
			}

			continue
		case sectionOther:
			flush()

			inPlace = !sectioned

			continue
		case sectionNone:
		}

		if !inPlace {
			continue
		}

		if statusItem(line) {
			// An earlier finding's status (reviewfindings.go), not a finding of its own.
			flush()

			continue
		}

		if m := listItem.FindStringSubmatch(line); m != nil && len(m[1]) < 2 {
			flush()

			item, inItem = []string{m[2]}, true

			continue
		}

		switch text := strings.TrimSpace(line); {
		case text == "" && prose:
			flush()
		case text == "":
		case inItem:
			item = append(item, text)
		case sectioned:
			item, inItem, prose = []string{text}, true, true
		}
	}

	flush()

	return out, sectioned
}

// priority is a finding's priority, as the reviewer gives one: P0 to P3.
var priority = regexp.MustCompile(`\bP[0-3]\b`)

func findingOf(text string, sectioned bool) (ReviewFinding, bool) {
	text = strings.TrimSpace(text)
	if !sectioned && !priority.MatchString(text) {
		return ReviewFinding{}, false
	}

	m := findingPlace.FindStringSubmatch(text)
	if m == nil || strings.Contains(m[1], "..") || strings.HasPrefix(m[1], "/") {
		return ReviewFinding{}, false
	}

	line, err := strconv.Atoi(m[2])
	if err != nil {
		return ReviewFinding{}, false
	}

	return ReviewFinding{Path: m[1], Line: line, Body: cutText(text, maxFindingBytes)}, true
}

type section int

const (
	sectionNone section = iota
	sectionFindings
	sectionOther
)

// findingSection says whether a line is a heading, or a field alone on its line, that starts the findings, another
// part of the summary, or neither.
func findingSection(line string) section {
	t := strings.TrimSpace(line)

	heading := strings.HasPrefix(t, "#") || (strings.HasPrefix(t, "**") && strings.HasSuffix(strings.TrimRight(t, ":"),
		"**"))
	name := strings.ToLower(strings.Trim(t, "#*: \t"))

	key, _, field := strings.Cut(strings.TrimLeft(t, "-* "), ":")
	key = strings.ToLower(strings.Trim(key, "* "))

	switch {
	case heading && findingName(name):
		return sectionFindings
	case !heading && field && findingName(key) && !listItem.MatchString(line):
		return sectionFindings
	case heading:
		return sectionOther
	default:
		return sectionNone
	}
}

func findingName(name string) bool {
	switch name {
	case "findings", "finding", "follow-ups", "follow ups", "followups", "follow-up", "blocking findings",
		"non-blocking findings":
		return true
	}

	return false
}
