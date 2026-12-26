package orchestration

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"math"
	"regexp"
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
// The findings and their states are kept in review_findings as each verdict is recorded, as pr-agent keeps the state
// its earlier review stored (pr_agent/algo/review_finding_state.py): a follow-up that reviews the same head again
// replaces its Task's result, and the ids its first result's findings were given must outlive it.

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
	// Head is the commit that fixed it, as the reviewer named it.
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
	// at is when the verdict that found it was recorded; a follow-up's verdict on the same Task is later.
	at     int64
	closed ClosedFinding
}

func (f *trackedFinding) open() bool { return f.closed.State == "" }

// findingLedger is every finding of a pull request's reviews, in the order they were found, as of time at: the
// findings with that time are the newest verdict's own.
type findingLedger struct {
	findings []*trackedFinding
	at       int64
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

// apply takes a review's result at head: the statuses it gives the open findings, then its new findings, which it
// returns with the findings it closed.
func (l *findingLedger) apply(task, head, result string) (closed, found []*trackedFinding) {
	open := map[string]*trackedFinding{}
	earlier := 0

	for _, f := range l.findings {
		if f.open() {
			open[f.ID] = f
		}

		if f.task == task {
			earlier++
		}
	}

	for _, s := range findingStatuses(result, open) {
		if s.state == FindingOpen {
			continue
		}

		f := open[s.id]
		f.closed = ClosedFinding{ReviewFinding: f.ReviewFinding, State: s.state, Head: s.sha, Reason: s.reason,
			TaskID: task}
		closed = append(closed, f)
	}

	// The ids go on from the Task's earlier verdicts, so a follow-up's findings never take an id its first gave.
	for i, f := range reviewFindings(result) {
		f.ID = findingID(task, earlier+i)
		f.Priority = priority.FindString(f.Body)
		t := &trackedFinding{ReviewFinding: f, task: task, head: head, at: l.at}
		l.findings = append(l.findings, t)
		found = append(found, t)
	}

	return closed, found
}

// findingID is the id of the i-th finding of review task.
func findingID(task string, i int) string {
	sum := sha256.Sum256([]byte(task + "/" + strconv.Itoa(i)))

	return hex.EncodeToString(sum[:4])
}

// findingsAsOf is the ledger of pull request pr's reviews as it stood at time at: what was found or closed later is
// left out.
func findingsAsOf(ctx context.Context, q *store.Queries, pr string, at int64) (findingLedger, error) {
	rows, err := q.ListReviewFindings(ctx, pr)
	if err != nil {
		return findingLedger{}, fmt.Errorf("reading the review findings of %s: %w", pr, err)
	}

	l := findingLedger{at: at}

	for _, r := range rows {
		if r.CreatedAt > at {
			continue
		}

		f := &trackedFinding{
			ReviewFinding: ReviewFinding{ID: r.ID, Priority: r.Priority, Path: r.Path, Line: int(r.Line), Body: r.Body},
			task:          r.TaskID, head: r.HeadSha, at: r.CreatedAt,
		}
		if r.State != FindingOpen && r.ClosedAt.Valid && r.ClosedAt.Int64 <= at {
			f.closed = ClosedFinding{ReviewFinding: f.ReviewFinding, State: r.State, Head: r.ClosedHead,
				Reason: r.Reason, TaskID: r.ClosedBy.String}
		}

		l.findings = append(l.findings, f)
	}

	return l, nil
}

// openFindings is the ledger of pull request pr's reviews now.
func openFindings(ctx context.Context, q *store.Queries, pr string) (findingLedger, error) {
	return findingsAsOf(ctx, q, pr, math.MaxInt64)
}

// reviewLedger is the ledger of pull request pr's reviews as review task's latest verdict left it, or as it is now
// when the Task has none.
func reviewLedger(ctx context.Context, q *store.Queries, pr, task string) (findingLedger, error) {
	verdicts, err := q.ListAllReviewVerdicts(ctx, pr)
	if err != nil {
		return findingLedger{}, fmt.Errorf("reading the review verdicts of %s: %w", pr, err)
	}

	at := int64(math.MaxInt64)

	for _, v := range verdicts {
		if v.TaskID == task {
			at = v.CreatedAt

			break
		}
	}

	return findingsAsOf(ctx, q, pr, at)
}

// recordFindings keeps what review task's verdict on head, recorded at now, says of pull request pr's findings: the
// earlier ones it closed and its new ones.
func recordFindings(ctx context.Context, q *store.Queries, now int64, task, pr, head, result string) error {
	l, err := findingsAsOf(ctx, q, pr, now)
	if err != nil {
		return err
	}

	l.at = now
	closed, found := l.apply(task, head, result)

	if len(closed) > 0 {
		may, err := mayCloseFindings(ctx, q, task, pr)
		if err != nil {
			return err
		}

		if !may {
			closed = nil
		}
	}

	for _, f := range closed {
		if err := q.CloseReviewFinding(ctx, store.CloseReviewFindingParams{
			State: f.closed.State, ClosedBy: sql.NullString{String: task, Valid: true}, ClosedHead: f.closed.Head,
			Reason: f.closed.Reason, Now: sql.NullInt64{Int64: now, Valid: true}, PullRequest: pr, ID: f.ID,
		}); err != nil {
			return fmt.Errorf("closing review finding %s: %w", f.ID, err)
		}
	}

	for _, f := range found {
		if err := q.InsertReviewFinding(ctx, store.InsertReviewFindingParams{
			PullRequest: pr, ID: f.ID, TaskID: task, HeadSha: head, Priority: f.Priority, Path: f.Path,
			Line: int64(f.Line), Body: f.Body, Now: now,
		}); err != nil {
			return fmt.Errorf("keeping review finding %s: %w", f.ID, err)
		}
	}

	return nil
}

// findingStatus is what a review said of an earlier finding.
type findingStatus struct {
	id, state, sha, reason string
}

// statusLine is a list item that gives one or more earlier findings' status, as deploy/profiles/reviewer.yaml asks:
// "- `<id>`: fixed <sha>", "- `<id>`: open" or "- `<id>`: withdrawn: <reason>", plus the shapes reviewers write in
// practice (parentheticals, priorities or short titles before the state, bold states, "still open", and several ids
// separated by "/" or ",").
var statusLine = regexp.MustCompile("(?i)^\\s*(?:[-*+]|[0-9]+[.)])\\s+\\**" +
	"(`?[0-9a-f]{8}`?\\**(?:\\s*[/,]\\s*\\**`?[0-9a-f]{8}`?\\**)*)" +
	"(?:" +
	"(?:\\s*(?:P[0-3]\\b|\\([^)]*\\)))*\\s*(?::|—|–|-)?\\s+" +
	"|(?:\\s*(?:P[0-3]\\b|\\([^)]*\\)))*\\s*(?::|—|–|-)\\s*" +
	"|[^\\n]*?(?::\\s+|(?:—|–)\\s*)" +
	")" +
	"\\**(fixed|still\\s+open|open|withdrawn)\\b\\.?\\**[:.]?\\s*(.*)$")

var statusFindingID = regexp.MustCompile("(?i)[0-9a-f]{8}")

// shortSHA is a commit as a reviewer may name it after "fixed".
var shortSHA = regexp.MustCompile("(?i)^\\(?(?:(?:in|at|by|commit)\\s+)?`?([0-9a-f]{7,40})`?\\b")

// findingStatuses are the statuses result gives the findings of open, the first for each. A finding given none, or
// one that cannot be read, stays open: nothing is closed without an explicit fixed with its commit or withdrawn with
// its reason.
func findingStatuses(result string, open map[string]*trackedFinding) []findingStatus {
	var (
		out  []findingStatus
		seen = map[string]bool{}
	)

	for line := range strings.SplitSeq(WithoutEvidenceReminder(result), "\n") {
		m := statusLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}

		state := strings.ToLower(m[2])
		if strings.HasSuffix(state, FindingOpen) {
			state = FindingOpen
		}

		rest := strings.TrimSpace(m[3])

		var (
			sha, reason string
			valid       = true
		)

		switch state {
		case FindingFixed:
			hit := shortSHA.FindStringSubmatch(rest)
			if hit == nil {
				valid = false
			} else {
				sha = strings.ToLower(hit[1])
			}
		case FindingWithdrawn:
			if reason = strings.TrimSpace(strings.TrimLeft(rest, ":—–- ")); reason == "" {
				valid = false
			}
		}

		for _, raw := range statusFindingID.FindAllString(m[1], -1) {
			id := strings.ToLower(raw)
			if open[id] == nil || seen[id] {
				continue
			}

			seen[id] = true
			if !valid {
				continue
			}

			out = append(out, findingStatus{id: id, state: state, sha: sha, reason: reason})
		}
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

// writeFindingStates states in the summary what became of the findings at review task's latest verdict: the earlier
// ones it closed or left open, and its new ones (issue #2503, row 1). A fixed finding is said here, never posted as a
// new one.
func writeFindingStates(b *strings.Builder, l findingLedger, task string) {
	var fixed, withdrawn, open, found []string

	for _, f := range l.findings {
		switch {
		case l.newOf(f, task):
			found = append(found, fmt.Sprintf("- New: `%s` %s", f.ID, f.place()))
		case f.closed.TaskID == task && f.closed.State == FindingFixed:
			fixed = append(fixed, fmt.Sprintf("- Fixed: `%s` %s in `%s`", f.ID, f.place(), short(f.closed.Head)))
		case f.closed.TaskID == task && f.closed.State == FindingWithdrawn:
			withdrawn = append(withdrawn, fmt.Sprintf("- Withdrawn: `%s` %s: %s", f.ID, f.place(),
				cutLine(f.closed.Reason, maxOpenFindingBytes)))
		case f.open():
			// Its text, as the summary of the round that found it is edited away and a finding off the diff has no
			// thread.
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

// newOf says whether f is a finding of review task's latest verdict.
func (l *findingLedger) newOf(f *trackedFinding, task string) bool {
	return f.task == task && f.at == l.at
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
