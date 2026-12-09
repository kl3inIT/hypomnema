package orchestration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// Review rounds follow up their earlier findings instead of posting them again (issue #2503). Each finding of a
// review gets an id, carried in a hidden marker in its line comment, as reviewdog marks each comment with its
// fingerprint (service/serviceutil/comment.go BuildMetaComment) and pr-agent each inline comment with a dedup marker
// (pr_agent/algo/inline_comment_dedup.py, from pr-agent #2037). A later round's reviewer gets the open findings with
// their ids and says of each whether it is fixed, open or withdrawn, as pr-agent gives its reviewer the findings
// earlier reviews stored (pr_agent/commands/pr_reviewer.py _load_previous_findings_context) and CodeRabbit confirms
// a fix before it resolves the thread (docs, "What happens to review comments after a push"). That the reviewer
// carries an id instead of a hash of the text is inference: a model words the same finding differently each round.
//
// The state is not kept in a table of its own: it is replayed from the results of the pull request's reviewer Tasks,
// in the order of their verdicts, as pr-agent rebuilds its finding state from what its earlier review stored
// (pr_agent/algo/review_finding_state.py) rather than from a database.

// The states of a finding: open until a later review says fixed or withdrawn.
const (
	FindingOpen      = "open"
	FindingFixed     = "fixed"
	FindingWithdrawn = "withdrawn"
)

// FindingMarker is the hidden marker of finding id's line comment, by which a later round finds its thread.
func FindingMarker(id string) string {
	return "<!-- hypomnema-finding " + id + " -->"
}

// FindingClosedMarker marks the App's reply that closed finding id's thread, so a retry does not reply again.
func FindingClosedMarker(id string) string {
	return "<!-- hypomnema-finding-closed " + id + " -->"
}

// ClosedFinding is an earlier finding a later review said was fixed or withdrawn: its thread is replied to and
// resolved.
type ClosedFinding struct {
	ReviewFinding
	State string
	// Head is the commit that fixed it, as the reviewer named it, else the head that review covered.
	Head string
	// Reason is why it was withdrawn.
	Reason string
	// TaskID is the review that closed it.
	TaskID string
}

// trackedFinding is a finding of a review of the pull request and what later reviews said of it.
type trackedFinding struct {
	ReviewFinding
	task, head string
	closed     ClosedFinding
}

func (f *trackedFinding) open() bool { return f.closed.State == "" }

// findingLedger is every finding of a pull request's reviews, in the order they were found.
type findingLedger struct {
	findings []*trackedFinding
}

// open are the findings no review has closed.
func (l *findingLedger) open() []*trackedFinding {
	var out []*trackedFinding

	for _, f := range l.findings {
		if f.open() {
			out = append(out, f)
		}
	}

	return out
}

// apply takes a review's result at head: the statuses it gives the open findings, then its new findings.
func (l *findingLedger) apply(task, head, result string) {
	open := map[string]*trackedFinding{}
	for _, f := range l.open() {
		open[f.ID] = f
	}

	for _, s := range findingStatuses(result, open) {
		f := open[s.id]
		if s.state == FindingOpen {
			continue
		}

		closed := ClosedFinding{ReviewFinding: f.ReviewFinding, State: s.state, Head: head, TaskID: task}

		switch s.state {
		case FindingFixed:
			if s.sha != "" {
				closed.Head = s.sha
			}
		case FindingWithdrawn:
			closed.Reason = s.reason
		}

		f.closed = closed
	}

	for i, f := range reviewFindings(result) {
		f.ID = findingID(task, i)
		f.Priority = priority.FindString(f.Body)
		l.findings = append(l.findings, &trackedFinding{ReviewFinding: f, task: task, head: head})
	}
}

// findingID is the id of the i-th finding of review task: stable, since a review's result never changes.
func findingID(task string, i int) string {
	sum := sha256.Sum256([]byte(task + "/" + strconv.Itoa(i)))

	return hex.EncodeToString(sum[:4])
}

// ledgerOf replays the reviews of verdicts, newest first as ListReviewVerdicts gives them, oldest first, up to and
// with review upTo, which is applied last even without a verdict; "" replays them all.
func ledgerOf(ctx context.Context, q *store.Queries, verdicts []store.ReviewVerdict, upTo string,
) (findingLedger, error) {
	var (
		l    findingLedger
		seen = map[string]bool{}
	)

	apply := func(id, head string) error {
		if seen[id] {
			return nil
		}

		seen[id] = true

		task, err := q.GetTask(ctx, id)
		if err != nil {
			return notFound(err, "task", id)
		}

		if !reviewerProfile(task.Profile) {
			return nil
		}

		if head == "" {
			head = reviewHead(task.Spec)
		}

		l.apply(task.ID, strings.ToLower(head), task.Result.String)

		return nil
	}

	for _, v := range slices.Backward(verdicts) {
		if v.TaskID == upTo {
			break
		}

		if err := apply(v.TaskID, v.HeadSha); err != nil {
			return l, err
		}
	}

	if upTo != "" {
		head := ""

		for _, v := range verdicts {
			if v.TaskID == upTo {
				head = v.HeadSha
			}
		}

		if err := apply(upTo, head); err != nil {
			return l, err
		}
	}

	return l, nil
}

// reviewLedger is the ledger of pull request pr's reviews, up to and with review upTo ("" for all).
func reviewLedger(ctx context.Context, q *store.Queries, pr, upTo string) (findingLedger, error) {
	verdicts, err := q.ListReviewVerdicts(ctx, pr)
	if err != nil {
		return findingLedger{}, fmt.Errorf("reading the review verdicts of %s: %w", pr, err)
	}

	return ledgerOf(ctx, q, verdicts, upTo)
}

// findingStatus is what a review said of an earlier finding.
type findingStatus struct {
	id, state, sha, reason string
}

// statusLine is a list item that gives an earlier finding's status, as deploy/profiles/reviewer.yaml asks:
// "- `<id>`: fixed <sha>", "- `<id>`: open" or "- `<id>`: withdrawn: <reason>".
var statusLine = regexp.MustCompile("(?i)^\\s*(?:[-*+]|[0-9]+[.)])\\s+\\**`?([0-9a-f]{8})`?\\**\\s*(?::|—|–|-)?\\s*" +
	"\\**(fixed|open|withdrawn)\\b\\**[:.]?\\s*(.*)$")

// shortSHA is a commit as a reviewer may name it after "fixed".
var shortSHA = regexp.MustCompile("(?i)^(?:in\\s+)?`?([0-9a-f]{7,40})`?\\b")

// findingStatuses are the statuses result gives the findings of open, the first for each. A finding given none, or
// one that cannot be read, stays open: nothing is closed without an explicit fixed or withdrawn.
func findingStatuses(result string, open map[string]*trackedFinding) []findingStatus {
	var (
		out  []findingStatus
		seen = map[string]bool{}
	)

	for line := range strings.SplitSeq(result, "\n") {
		m := statusLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}

		id := strings.ToLower(m[1])
		if open[id] == nil || seen[id] {
			continue
		}

		seen[id] = true
		s := findingStatus{id: id, state: strings.ToLower(m[2])}
		rest := strings.TrimSpace(m[3])

		switch s.state {
		case FindingFixed:
			if sha := shortSHA.FindStringSubmatch(rest); sha != nil {
				s.sha = strings.ToLower(sha[1])
			}
		case FindingWithdrawn:
			s.reason = strings.TrimSpace(strings.TrimLeft(rest, ":—–- "))
		}

		out = append(out, s)
	}

	return out
}

// statusItem says whether a line gives an earlier finding's status: it is not a finding of its own.
func statusItem(line string) bool {
	return statusLine.MatchString(line)
}

// place is a finding's `path:line`, with its priority before it when it has one.
func (f ReviewFinding) place() string {
	p := "`" + f.Path + ":" + strconv.Itoa(f.Line) + "`"
	if f.Priority != "" {
		p = f.Priority + " " + p
	}

	return p
}

// maxOpenFindingBytes bounds each open finding's text in a later round's spec, and maxStillOpenBytes in the summary.
const (
	maxOpenFindingBytes = 600
	maxStillOpenBytes   = 300
)

// cutLine is text on one line, cut to at most n bytes at a rune's edge.
func cutLine(text string, n int) string {
	text = strings.Join(strings.Fields(text), " ")
	if len(text) <= n {
		return text
	}

	text = text[:n]
	for !utf8.ValidString(text) {
		text = text[:len(text)-1]
	}

	return text + "…"
}

// writeOpenFindings lists the open findings of the pull request's earlier reviews in a review's spec, for the reviewer
// to give each a status (deploy/profiles/reviewer.yaml).
func writeOpenFindings(b *strings.Builder, l findingLedger) {
	open := l.open()
	if len(open) == 0 {
		return
	}

	b.WriteString("\n## Open findings\n\nThe findings of earlier reviews of this pull request that no review has " +
		"closed, each with its id. Give each a status under `## Earlier findings`, as your rules say.\n\n")

	for _, f := range open {
		fmt.Fprintf(b, "- `%s` %s, found at `%s`: %s\n", f.ID, f.place(), short(f.head),
			cutLine(f.Body, maxOpenFindingBytes))
	}
}

// writeFindingStates states in the summary what became of the findings at review task: the earlier ones it closed or
// left open, and its new ones (issue #2503, row 1). A fixed finding is said here, never posted as a new one.
func writeFindingStates(b *strings.Builder, l findingLedger, task string) {
	var fixed, withdrawn, open, found []string

	for _, f := range l.findings {
		switch {
		case f.task == task:
			found = append(found, fmt.Sprintf("- New: `%s` %s", f.ID, f.place()))
		case f.closed.TaskID == task && f.closed.State == FindingFixed:
			fixed = append(fixed, fmt.Sprintf("- Fixed: `%s` %s in `%s`", f.ID, f.place(), short(f.closed.Head)))
		case f.closed.TaskID == task && f.closed.State == FindingWithdrawn:
			withdrawn = append(withdrawn, fmt.Sprintf("- Withdrawn: `%s` %s: %s", f.ID, f.place(),
				cutLine(f.closed.Reason, maxOpenFindingBytes)))
		case f.open():
			// Its text, as the summary of the round that found it is edited away and a P3 has no thread.
			open = append(open, fmt.Sprintf("- Still open: `%s` %s: %s", f.ID, f.place(),
				cutLine(f.Body, maxStillOpenBytes)))
		}
	}

	if len(fixed)+len(withdrawn)+len(open)+len(found) == 0 {
		return
	}

	fmt.Fprintf(b, "**Findings:** %d fixed, %d withdrawn, %d still open, %d new.\n", len(fixed), len(withdrawn),
		len(open), len(found))

	for _, lines := range [][]string{fixed, withdrawn, open, found} {
		for _, line := range lines {
			b.WriteString(line + "\n")
		}
	}

	b.WriteString("\n")
}

// closedFindings are every finding the ledger's reviews closed: a thread whose reply or resolve failed, or whose
// review's comments were never posted, is caught up by the next round's.
func closedFindings(l findingLedger) []ClosedFinding {
	var out []ClosedFinding

	for _, f := range l.findings {
		if !f.open() {
			out = append(out, f.closed)
		}
	}

	return out
}
