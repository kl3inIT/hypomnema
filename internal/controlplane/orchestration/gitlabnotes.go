package orchestration

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// A review's result on a GitLab merge request (issue #2930): one plain note, edited in place, behind its repository's
// own switch, as CodeRabbit keeps commit_status apart from its review. It does not hang on the review status, which is
// off on GitLab (issue #2265), so it has a queue of its own: a verdict recorded while the switch is on queues a row,
// and each pass of the follower tries it until it is written, no longer applies, is refused, or
// gitLabNoteWindow has passed. GitHub's comments (reviewcomments.go) do not use any of this.

// gitLabNoteWindow is how long a queued note is tried, as a review status is.
const gitLabNoteWindow = reviewStatusWindow

// The outcomes of a queued note.
const (
	notePosted      = "posted"
	noteClosed      = "closed"
	noteMoved       = "moved"
	noteSwitchedOff = "switched_off"
	noteUnfollowed  = "unfollowed"
	noteRefused     = "refused"
	noteExpired     = "expired"
)

// The most bytes of a note, of one open finding in it, and of any other text. A finding that no longer fits is
// counted, never dropped quietly.
const (
	maxGitLabNoteBytes    = 30000
	maxGitLabFindingBytes = 1500
	maxGitLabShortBytes   = 300
)

// ReviewNote is the note to keep on a merge request: Body starts with ReviewSummaryMarker. Due is asked right before
// the note is written, after everything read for it; its error means that nothing may be written.
type ReviewNote struct {
	Request githost.Request
	Head    string
	Body    string
	Due     func(context.Context) error
}

// errNoteEnded says that a note's row ended or was replaced while GitLab was asked.
var errNoteEnded = errors.New("the queued note no longer waits")

// The note's fixed words, for the team that reads the merge request. No setting says a repository's language, so they
// are English.
const (
	noteTitle            = "**Automated review** of `%s`"
	noteCorrect          = "No serious problems found."
	noteCorrectStillOpen = "The review passed, but serious findings listed below are still open."
	noteIncorrect        = "Problems found that should be fixed."
	noteIncorrectNoList  = "Problems found that should be fixed, but the review listed no separate findings."
	noteBlocked          = "The review could not be completed, so this version has not been fully checked."
	noteSaid             = "The review said: "
	noteOpenTitle        = "**Open findings (%d)**"
	noteNoLine           = "(no line given)"
	noteEarlierTitle     = "**Raised in an earlier review without a line; not tracked whether fixed (%d)**"
	noteFixedTitle       = "**Fixed since (%d)**"
	noteWithdrawnTitle   = "**Withdrawn (%d)**"
	noteOmitted          = "%d more not shown here."
	noteFooter           = "This note is written automatically and updated after each new review."
)

// notePriorities are the headings of the open findings, in their order.
var notePriorities = []struct{ priority, title string }{
	{"P0", "P0 · critical"},
	{"P1", "P1 · serious"},
	{"P2", "P2 · fix eventually"},
	{"P3", "P3 · nice to have"},
	{"", "No priority given"},
}

// gitLabCommentsEnabled reports whether repo's switch is on; an unregistered repository's is off.
func gitLabCommentsEnabled(ctx context.Context, q *store.Queries, repo githost.Repo) (bool, error) {
	on, err := q.GitLabReviewCommentsOfRepo(ctx, store.GitLabReviewCommentsOfRepoParams{
		Host: repo.Host, Path: repo.Path,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("reading the review comments setting of %s/%s: %w", repo.Host, repo.Path, err)
	}

	return on != 0, nil
}

// endSwitchedOffReviewNotes ends the waiting notes of repositories whose switch is now off.
func endSwitchedOffReviewNotes(ctx context.Context, q *store.Queries, now int64) error {
	if err := q.EndSwitchedOffGitLabReviewNotes(ctx, sql.NullInt64{Int64: now, Valid: true}); err != nil {
		return fmt.Errorf("ending the review notes of repositories switched off: %w", err)
	}

	return nil
}

// gitLabRequest is the merge request pr names, false for another host's pull request.
func gitLabRequest(ctx context.Context, q *store.Queries, pr string) (githost.Request, bool) {
	var kind githost.Kind

	kindOf := registeredKind(ctx, q)
	r, ok := githost.ParseRequest(pr, func(h string) (githost.Kind, bool) {
		resolved, known := kindOf(h)
		kind = resolved

		return resolved, known
	})

	return r, ok && kind == githost.GitLab
}

// assignedRequest reports whether review task was given pull request pr. A review's result may name another
// (reviewReport), which is enough to record a verdict here but not to write under the Connection's account.
func assignedRequest(ctx context.Context, q *store.Queries, task, pr string) (bool, error) {
	t, err := q.GetTask(ctx, task)
	if err != nil {
		return false, notFound(err, "task", task)
	}

	return strings.EqualFold(specReviewTarget(t.Spec, registeredKind(ctx, q)), pr), nil
}

// assignedFindings is l without the findings of reviews that were not given pull request pr.
func assignedFindings(ctx context.Context, q *store.Queries, l findingLedger, pr string) (findingLedger, error) {
	given := map[string]bool{}
	out := findingLedger{at: l.at}

	for _, f := range l.findings {
		ok, seen := given[f.task]
		if !seen {
			var err error
			if ok, err = assignedRequest(ctx, q, f.task, pr); err != nil {
				return findingLedger{}, err
			}

			given[f.task] = ok
		}

		if ok {
			out.findings = append(out.findings, f)
		}
	}

	return out, nil
}

// queueGitLabNote queues the note of review task's verdict on head when pr is the merge request the Task was given,
// of a repository whose switch is on.
func queueGitLabNote(ctx context.Context, q *store.Queries, now int64, task, pr, head, verdict, result string) error {
	if !fullSHA.MatchString(head) {
		return nil
	}

	r, ok := gitLabRequest(ctx, q, pr)
	if !ok {
		return nil
	}

	on, err := gitLabCommentsEnabled(ctx, q, r.Repo)
	if err != nil || !on {
		return err
	}

	if given, err := assignedRequest(ctx, q, task, pr); err != nil || !given {
		return err
	}

	unplaced := unplacedFindings(result)
	reason := ""

	if verdict == "blocked" || (verdict == "incorrect" && len(unplaced) == 0 && len(reviewFindings(result)) == 0) {
		reason = reviewReason(result)
	}

	var earlier []string

	last, err := q.LatestGitLabReviewNote(ctx, pr)

	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return fmt.Errorf("reading the last review note of %s: %w", pr, err)
	default:
		if earlier, err = earlierUnplaced(last, unplaced); err != nil {
			return err
		}
	}

	unplacedJSON, err := json.Marshal(append([]string{}, unplaced...))
	if err != nil {
		return err
	}

	earlierJSON, err := json.Marshal(append([]string{}, earlier...))
	if err != nil {
		return err
	}

	if err := q.QueueGitLabReviewNote(ctx, store.QueueGitLabReviewNoteParams{
		PullRequest: pr, HeadSha: head, RepoHost: r.Repo.Host, Repo: r.Repo.Path, TaskID: task, Verdict: verdict,
		Reason: reason, Unplaced: string(unplacedJSON), EarlierUnplaced: string(earlierJSON), Now: now,
	}); err != nil {
		return fmt.Errorf("queueing the review note of %s: %w", pr, err)
	}

	return nil
}

// earlierUnplaced are the findings without a line of the verdicts up to last that now does not repeat, the newest
// first: nothing tracks them, and editing the note would lose them.
func earlierUnplaced(last store.GitlabReviewNote, now []string) ([]string, error) {
	var fresh, older []string
	if err := json.Unmarshal([]byte(last.Unplaced), &fresh); err != nil {
		return nil, fmt.Errorf("reading the findings of the last review note: %w", err)
	}

	if err := json.Unmarshal([]byte(last.EarlierUnplaced), &older); err != nil {
		return nil, fmt.Errorf("reading the earlier findings of the last review note: %w", err)
	}

	var out []string

	for _, f := range append(fresh, older...) {
		if !slices.Contains(now, f) && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}

	return out, nil
}

// noFinding is an item that says there is none.
var noFinding = regexp.MustCompile(`(?i)^\W*(?:none|nothing|n/a|no (?:\S+ ){0,3}(?:findings?|issues?|problems?|` +
	`follow-?ups?|defects?))\b[^:]{0,40}$`)

// unplacedFindings are the findings of a review that the ledger does not keep (reviewFindings), as they name no line
// or are no list item.
func unplacedFindings(result string) []string {
	items, sectioned := findingItems(result)

	var out []string

	for _, item := range items {
		if _, placed := findingOf(item.text, sectioned); placed && !item.prose {
			continue
		}

		text := strings.TrimSpace(item.text)
		if text == "" || noFinding.MatchString(text) || (item.prose && strings.HasSuffix(text, ":")) ||
			(!sectioned && !priority.MatchString(text)) {
			continue
		}

		if text = cutText(text, maxFindingBytes); !slices.Contains(out, text) {
			out = append(out, text)
		}
	}

	return out
}

// reviewReasonField is a line that is a field of a review's summary, not a sentence.
var reviewReasonField = regexp.MustCompile(`(?i)^\W*(?:execution|commands?|checks?|findings?|follow-?ups?|reviewed?|` +
	`pull request|merge request|task|run|branch|base)\b[^:.]{0,30}:`)

// reviewReason is the first sentence line of a review before its first heading, list or code: what stopped a blocked
// review, or what an incorrect one says instead of findings. Lists and code there are its commands and their output.
func reviewReason(result string) string {
	for line := range strings.SplitSeq(result, "\n") {
		line = strings.TrimSpace(line)

		switch {
		case line == "" || summaryField(line) || reviewReasonField.MatchString(line):
			continue
		case strings.HasPrefix(line, "#"), strings.HasPrefix(line, "```"), strings.HasPrefix(line, "~~~"),
			strings.HasPrefix(line, "$"), strings.HasPrefix(line, "|"), findingsHeading(line),
			listItem.MatchString(line):
			return ""
		default:
			return cutLine(line, maxFindingBytes)
		}
	}

	return ""
}

// PostGitLabNotes writes each queued note whose merge request is still open at its head, and ends the others with
// their reason. A failure that may pass leaves its note for the next pass; the errors are returned joined, after
// every one was tried.
func (s *Service) PostGitLabNotes(ctx context.Context, host ReviewStatusHost) error {
	q := s.read()

	waiting, err := q.WaitingGitLabReviewNotes(ctx)
	if err != nil {
		return fmt.Errorf("listing the review notes to post: %w", err)
	}

	var errs []error

	for _, row := range waiting {
		outcome, failure := s.postGitLabNote(ctx, q, host, row)
		if failure != nil {
			errs = append(errs, fmt.Errorf("writing the review note of %s: %w", row.PullRequest, failure))
		}

		said := row.Error
		if failure != nil {
			said = failure.Error()
		}

		if outcome == "" && said == row.Error {
			continue
		}

		err := s.write(ctx, func(q *store.Queries, now int64) error {
			if outcome == "" {
				return q.FailGitLabReviewNote(ctx, store.FailGitLabReviewNoteParams{
					Error: said, PullRequest: row.PullRequest, HeadSha: row.HeadSha, QueuedAt: row.QueuedAt,
				})
			}

			return q.FinishGitLabReviewNote(ctx, store.FinishGitLabReviewNoteParams{
				Now: sql.NullInt64{Int64: now, Valid: true}, Outcome: nullString(outcome), Error: said,
				PullRequest: row.PullRequest, HeadSha: row.HeadSha, TaskID: row.TaskID, Verdict: row.Verdict,
				QueuedAt: row.QueuedAt,
			})
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("keeping the review note of %s: %w", row.PullRequest, err))
		}
	}

	return errors.Join(errs...)
}

// postGitLabNote writes row's note and says what became of it: "" with an error to try it again, and "" alone when the
// row is no longer this one to end.
func (s *Service) postGitLabNote(ctx context.Context, q *store.Queries, host ReviewStatusHost,
	row store.GitlabReviewNote,
) (string, error) {
	if s.clock.Now().UnixMilli()-row.QueuedAt > gitLabNoteWindow.Milliseconds() {
		return noteExpired, nil
	}

	r, ok := gitLabRequest(ctx, q, row.PullRequest)
	if !ok || host.Read == nil || host.Note == nil {
		return noteUnfollowed, nil
	}

	if on, err := gitLabCommentsEnabled(ctx, q, r.Repo); err != nil || !on {
		return endedUnless(err, noteSwitchedOff)
	}

	st, err := host.Read(ctx, githost.GitLab, r)

	switch {
	case errors.Is(err, ErrCannotFollow):
		return noteUnfollowed, nil
	case errors.Is(err, githost.ErrRequestGone):
		return noteRefused, err
	case err != nil:
		return "", err
	case st.Status != githost.RequestOpen:
		return noteClosed, nil
	case !strings.EqualFold(st.Head, row.HeadSha):
		return noteMoved, nil
	}

	ledger, err := findingsAsOf(ctx, q, row.PullRequest, row.QueuedAt)
	if err != nil {
		return "", err
	}

	if ledger, err = assignedFindings(ctx, q, ledger, row.PullRequest); err != nil {
		return "", err
	}

	body, err := gitLabNoteBody(row, ledger, s.mask.String)
	if err != nil {
		return "", err
	}

	due := func(ctx context.Context) error {
		n, err := q.GitLabReviewNoteWaits(ctx, store.GitLabReviewNoteWaitsParams{
			PullRequest: row.PullRequest, HeadSha: row.HeadSha, TaskID: row.TaskID, Verdict: row.Verdict,
			QueuedAt: row.QueuedAt,
		})
		if err != nil {
			return fmt.Errorf("reading whether the review note still waits: %w", err)
		}

		if n == 0 {
			return errNoteEnded
		}

		return nil
	}

	err = host.Note(ctx, ReviewNote{Request: r, Head: row.HeadSha, Body: body, Due: due})

	switch {
	case errors.Is(err, errNoteEnded):
		// What ended or replaced the row has already said what becomes of it.
		return "", nil
	case errors.Is(err, ErrCannotFollow):
		return noteUnfollowed, nil
	case errors.Is(err, githost.ErrNoteRefused):
		return noteRefused, err
	case err != nil:
		return "", err
	}

	return notePosted, nil
}

func endedUnless(err error, outcome string) (string, error) {
	if err != nil {
		return "", err
	}

	return outcome, nil
}

// gitLabNoteBody is the note of row's verdict: its result, the findings still open and those closed since, from the
// ledger as the verdict left it. mask hides secrets again, as one may have been read after the result was kept masked
// (Service.maskResult).
func gitLabNoteBody(row store.GitlabReviewNote, l findingLedger, mask func(string) string) (string, error) {
	var unplaced, earlier []string
	if err := json.Unmarshal([]byte(row.Unplaced), &unplaced); err != nil {
		return "", fmt.Errorf("reading the findings of the review note: %w", err)
	}

	if err := json.Unmarshal([]byte(row.EarlierUnplaced), &earlier); err != nil {
		return "", fmt.Errorf("reading the earlier findings of the review note: %w", err)
	}

	open, serious, fresh := map[string][]string{}, false, len(unplaced)

	for _, f := range l.findings {
		if f.at == row.QueuedAt && f.task == row.TaskID {
			fresh++
		}

		if !f.open() {
			continue
		}

		serious = serious || f.Priority == "P0" || f.Priority == "P1"
		open[f.Priority] = append(open[f.Priority],
			"- "+notePlace(mask, f.ReviewFinding)+": "+noteText(mask, uncut(f.Body), maxGitLabFindingBytes, "  "))
	}

	for _, text := range unplaced {
		p := priority.FindString(text)
		serious = serious || p == "P0" || p == "P1"
		open[p] = append(open[p], "- "+noteNoLine+" "+noteText(mask, uncut(text), maxGitLabFindingBytes, "  "))
	}

	b := &noteBuilder{}
	b.line(ReviewSummaryMarker)
	b.line(fmt.Sprintf(noteTitle, short(row.HeadSha)) + "\n")
	b.line(noteResult(row.Verdict, serious, fresh))

	if row.Reason != "" {
		b.line("\n" + noteSaid + noteText(mask, row.Reason, maxGitLabShortBytes, ""))
	}

	total := 0
	for _, items := range open {
		total += len(items)
	}

	if total > 0 {
		b.line("\n" + fmt.Sprintf(noteOpenTitle, total))
	}

	for _, p := range notePriorities {
		b.section(p.title, open[p.priority])
	}

	if len(earlier) > 0 {
		var items []string
		for _, text := range earlier {
			items = append(items, "- "+noteText(mask, cutLine(uncut(text), maxFindingBytes), maxGitLabShortBytes, "  "))
		}

		b.section(fmt.Sprintf(noteEarlierTitle, len(items)), items)
	}

	var fixed, withdrawn []string

	for _, f := range slices.Backward(l.findings) {
		item := "- " + notePlace(mask, f.ReviewFinding)

		switch f.closed.State {
		case FindingFixed:
			fixed = append(fixed, item+" in `"+short(f.closed.Head)+"`: "+
				noteText(mask, cutLine(uncut(f.Body), maxFindingBytes), maxGitLabShortBytes, "  "))
		case FindingWithdrawn:
			withdrawn = append(withdrawn, item+": "+
				noteText(mask, cutLine(f.closed.Reason, maxFindingBytes), maxGitLabShortBytes, "  "))
		}
	}

	if len(fixed) > 0 {
		b.section(fmt.Sprintf(noteFixedTitle, len(fixed)), fixed)
	}

	if len(withdrawn) > 0 {
		b.section(fmt.Sprintf(noteWithdrawnTitle, len(withdrawn)), withdrawn)
	}

	b.line("\n---\n\n" + noteFooter)

	return b.text.String(), nil
}

// noteResult is the verdict in plain words. It never says that the review blocks: a note does not.
func noteResult(verdict string, serious bool, fresh int) string {
	switch {
	case verdict == "blocked":
		return noteBlocked
	case verdict == "incorrect" && fresh == 0 && !serious:
		return noteIncorrectNoList
	case verdict == "incorrect":
		return noteIncorrect
	case serious:
		return noteCorrectStillOpen
	default:
		return noteCorrect
	}
}

// notePlace is a finding's `path:line`; a path has no character that needs neutralizing (findingPlace).
func notePlace(mask func(string) string, f ReviewFinding) string {
	f.Priority, f.Path = "", mask(f.Path)

	return f.place()
}

// uncut takes away what cutText says of the Task's result, which the note's readers cannot open.
func uncut(text string) string {
	if kept, ok := strings.CutSuffix(text, cutNote); ok {
		return kept + "…"
	}

	return text
}

// noteBuilder writes a note within maxGitLabNoteBytes, counting what no longer fits.
type noteBuilder struct{ text strings.Builder }

func (b *noteBuilder) line(text string) { b.text.WriteString(text + "\n") }

func (b *noteBuilder) section(title string, items []string) {
	if len(items) == 0 {
		return
	}

	// A title in bold already is a section's own; the priorities' are under the open findings'.
	if !strings.HasPrefix(title, "**") {
		title = "*" + title + "*"
	}

	b.line("\n" + title + "\n")

	for i, item := range items {
		if b.text.Len()+len(item) > maxGitLabNoteBytes {
			b.line("- " + fmt.Sprintf(noteOmitted, len(items)-i))

			return
		}

		b.line(item)
	}
}
