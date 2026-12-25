package orchestration

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// What a review found missing from a pull request's Verification section, but does not block for, stands in a section
// of its summary (deploy/profiles/reviewer.yaml; owner, 2026-12-25, issue #2976): omp's reviewer leaves what does not
// block out of its verdict too (packages/coding-agent/src/prompts/agents/reviewer.md:129). Everything that reads a
// summary for findings reads it without that section; the author is told of it in the message or Task it gets anyway.
// The section's name is ours (inference).

const reminderName = "evidence reminder"

// reminderEmpty is a section that says nothing is missing, though the reviewer was asked to leave it out then.
var reminderEmpty = regexp.MustCompile(`(?i)^\W*(?:none|nothing|n/a)?(?:\s+(?:is\s+)?missing)?\W*$`)

// EvidenceReminder is what a review summary lists under its evidence reminder, "" when it has none. The reviewer eval
// (evals/reviewer) grades with it.
func EvidenceReminder(summary string) string {
	_, reminder := splitReminder(summary)

	return reminder
}

// WithoutEvidenceReminder is a review summary without its evidence reminder: what its findings are read from.
func WithoutEvidenceReminder(summary string) string {
	rest, _ := splitReminder(summary)

	return rest
}

// splitReminder takes the evidence reminder out of a review summary. The section starts at its heading, bold line or
// field and ends at the next heading that is not below it, or at one of any shape that starts another known part of
// the summary: a finding after it must not be lost with it.
func splitReminder(summary string) (rest, reminder string) {
	if !strings.Contains(strings.ToLower(summary), reminderName) {
		return summary, ""
	}

	var (
		kept, cut []string
		// level is the open section's: its number of #, or belowHeadings for a bold line or a field; 0 outside one.
		level int
		lines = strings.Split(summary, "\n")
		code  = codeLines(lines)
	)

	for i, line := range lines {
		if !code[i] {
			if l, value, ok := reminderStart(line); ok {
				level = l

				if value != "" {
					cut = append(cut, value)
				}

				continue
			}

			if level > 0 && endsReminder(line, level) {
				level = 0
			}
		}

		if level > 0 {
			cut = append(cut, line)
		} else {
			kept = append(kept, line)
		}
	}

	if len(kept) == len(lines) {
		return summary, ""
	}

	reminder = strings.TrimSpace(strings.Join(cut, "\n"))
	if reminderEmpty.MatchString(reminder) {
		reminder = ""
	}

	return strings.Join(kept, "\n"), reminder
}

// belowHeadings is the level of a bold line or a field: Markdown's headings go to 6.
const belowHeadings = 7

// headingLevel is the level of a line that is a heading, or bold as a whole, and its name; 0 for any other.
func headingLevel(line string) (int, string) {
	t := strings.TrimSpace(line)
	name := strings.ToLower(strings.Trim(t, "#*: \t"))

	if n := len(t) - len(strings.TrimLeft(t, "#")); n > 0 {
		return min(n, belowHeadings-1), name
	}

	if strings.HasPrefix(t, "**") && strings.HasSuffix(strings.TrimRight(t, ":"), "**") {
		return belowHeadings, name
	}

	return 0, ""
}

// reminderStart says whether line starts the section, at what level, with the text a field has on its line.
func reminderStart(line string) (level int, value string, ok bool) {
	if level, name := headingLevel(line); level > 0 {
		return level, "", strings.HasPrefix(name, reminderName)
	}

	if listItem.MatchString(line) {
		return 0, "", false
	}

	key, value, field := strings.Cut(line, ":")
	if !field || !strings.EqualFold(strings.Trim(key, "* \t"), reminderName) {
		return 0, "", false
	}

	return belowHeadings, strings.TrimSpace(strings.TrimLeft(value, "* ")), true
}

func endsReminder(line string, level int) bool {
	if findingSection(line) == sectionFindings {
		return true
	}

	l, name := headingLevel(line)

	return l > 0 && (l <= level || name == "earlier findings" || name == "execution")
}

// codeLines marks the lines inside a closed code fence, whose # and names are no headings.
func codeLines(lines []string) []bool {
	var (
		out   = make([]bool, len(lines))
		fence string
		start int
	)

	for i, line := range lines {
		t := strings.TrimSpace(line)

		switch m := noteFence.FindStringSubmatch(t); {
		case fence == "" && m != nil:
			fence, start = m[1], i
		case fence != "" && len(t) >= len(fence) && strings.Trim(t, fence[:1]) == "":
			for j := start; j <= i; j++ {
				out[j] = true
			}

			fence = ""
		}
	}

	return out
}

// reminderNote is what the author is told of a review's reminder, after the step its message or Task asks for: OpenClaw
// has a contributor edit the description for missing proof (CONTRIBUTING.md:117) and t3code names the exact gap
// (.agents/skills/contribution-triage/SKILL.md:96). "" without a reminder.
func reminderNote(reminder string) string {
	if reminder == "" {
		return ""
	}

	return "\n\n## Evidence reminder\n\nThe review found this missing from the pull request's Verification section. It " +
		"blocks nothing: add to the body with `publish_pr_body` what you have or can run now, say there what you " +
		"cannot get or attach, such as a picture, and go on with the step above. It holds neither auto-merge nor " +
		"`finish`. Never push a commit for it: a new head needs a new review.\n\n" + cutText(reminder, maxFindingBytes)
}

// reminderOfVerdict is the reminder of the review that gave v, when v is a correct verdict its Task's result still
// states: a follow-up on the Task may have reviewed another head since.
func reminderOfVerdict(ctx context.Context, q *store.Queries, v *store.ReviewVerdict) (string, error) {
	if v == nil || v.Verdict != "correct" {
		return "", nil
	}

	review, err := q.GetTask(ctx, v.TaskID)
	if err != nil {
		return "", notFound(err, "task", v.TaskID)
	}

	verdict, head := ReviewVerdict(review.Result.String)
	if verdict != v.Verdict || head == "" || !sameCommit(head, v.HeadSha) {
		return "", nil
	}

	return EvidenceReminder(review.Result.String), nil
}

// reminderOfHead is the reminder of pull request pr's review of head.
func reminderOfHead(ctx context.Context, q *store.Queries, pr, head string) (string, error) {
	if head == "" {
		return "", nil
	}

	verdicts, err := q.ListReviewVerdicts(ctx, pr)
	if err != nil {
		return "", fmt.Errorf("reading the review verdicts of %s: %w", pr, err)
	}

	return reminderOfVerdict(ctx, q, verdictOfHead(verdicts, head))
}
