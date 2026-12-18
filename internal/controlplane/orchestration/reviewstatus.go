package orchestration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// The review status is queued by full commit SHA. The follower checks that the PR is still open
// at that SHA before it posts. GitHub requires hypomnema/review after the owner enables the branch
// rule (issue #1937). An open worker head starts pending. A correct verdict passes it, an incorrect
// verdict fails it, and a blocked review leaves it pending. Quick Tasks are exempt on the heads
// they reported publishing. The GitHub App observes every PR on open, push and reopen, and a PR no worker made is
// reviewed too (issue #2262, reviewoutside.go).
// reviewStatusWindow is how long a queued status is tried before it is dropped, as a branch without a pull
// request is dropped after its lookup window (lookUpWindow; Coder's NoPRRetryWindow).
const reviewStatusWindow = 24 * time.Hour

// A quick Task's branch without a pull request yet is looked up every pass for noRequestFastFor, then every
// noRequestSlowEvery, for reviewStatusWindow (review round 2). As the follower's lookup (Coder's NoPRBackoff then
// NoPRRetryWindow, coderd/x/gitsync/worker.go:38-53), but kept for the day a slow worker may take to open it; the
// slower phase, which bounds the host's requests for a branch that never gets one, is this change's choice.
const (
	noRequestFastFor   = 10 * time.Minute
	noRequestSlowEvery = 15 * time.Minute
)

// The outcomes of a queued status.
const (
	statusPosted     = "posted"
	statusClosed     = "closed"
	statusMoved      = "moved"
	statusUnfollowed = "unfollowed"
	statusExpired    = "expired"
	statusSuperseded = "superseded"
)

// ReviewStatus is the state to post on the full SHA read from the host. TaskID is empty for a PR
// outside worker review.
type ReviewStatus struct {
	PullRequest string
	Kind        githost.Kind
	Request     githost.Request
	Head        string
	State       githost.StatusState
	Description string
	TaskID      string
}

// ReviewStatusHost finds a branch's pull request, reads one and posts a status at its host; the control plane
// gives it the repository's token. Each says ErrCannotFollow when it holds none.
type ReviewStatusHost struct {
	Find ReadPullRequest
	Read func(ctx context.Context, kind githost.Kind, r githost.Request) (githost.RequestState, error)
	Post func(ctx context.Context, s ReviewStatus) error
	// Review posts a verdict's summary and line comments on a GitHub pull request (issue #2262), with the GitHub
	// App's token; ErrCannotFollow when the App does not cover its repository. Nil posts none.
	Review func(ctx context.Context, c ReviewComments) error
	// AutoMerge turns the host's auto-merge on or off for a pull request no worker made (issue #2510), with the
	// GitHub App's token on GitHub; ErrCannotFollow when it holds none. Nil turns none on.
	AutoMerge func(ctx context.Context, a AutoMergeChange) (githost.AutoMergeResult, error)
}

// fullSHA is a whole commit SHA, lowercase hex, as a host names a head.
var fullSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// reviewStatusEnabled reports whether the control plane posts its review commit status on pull or merge requests
// of repo (issue #2265). A registered repository uses its configured switch; an unregistered one defaults to on on
// GitHub and off on GitLab.
func reviewStatusEnabled(ctx context.Context, q *store.Queries, kind githost.Kind, repo githost.Repo) (bool, error) {
	on, err := q.ReviewStatusOfRepo(ctx, store.ReviewStatusOfRepoParams{Host: repo.Host, Path: repo.Path})
	if errors.Is(err, sql.ErrNoRows) {
		return kind != githost.GitLab, nil
	}

	if err != nil {
		return false, fmt.Errorf("reading the review status setting of %s/%s: %w", repo.Host, repo.Path, err)
	}

	return on != 0, nil
}

// queueVerdictStatus queues the status of a verdict on head, replacing what that head had; an abbreviated head is
// not queued. It reports whether a status was queued.
func queueVerdictStatus(ctx context.Context, q *store.Queries, now int64, taskID, pr, head, verdict string,
) (bool, error) {
	if !fullSHA.MatchString(head) {
		return false, nil
	}

	kind := githost.GitHub
	kindOf := registeredKind(ctx, q)
	if request, ok := githost.ParseRequest(pr, func(h string) (githost.Kind, bool) {
		resolved, known := kindOf(h)
		kind = resolved

		return resolved, known
	}); ok {
		enabled, err := reviewStatusEnabled(ctx, q, kind, request.Repo)
		if err != nil {
			return false, err
		}

		if !enabled {
			return false, nil
		}
	}

	if err := q.QueueReviewVerdictStatus(ctx, store.QueueReviewVerdictStatusParams{
		PullRequest: pr, HeadSha: head, TaskID: nullString(taskID), Reason: verdict, Now: now,
	}); err != nil {
		return false, fmt.Errorf("queueing the review status of %s: %w", pr, err)
	}

	return true, nil
}

// keepNoReview keeps a quick Task that succeeded with a repository, so its pull request gets success "no review
// needed" (review round 1): with the pull request its report's evidence names, if any, as the follower's hint.
func keepNoReview(ctx context.Context, q *store.Queries, now int64, task store.Task) error {
	if task.Kind != "quick" || reviewerProfile(task.Profile) {
		return nil
	}

	run, err := q.GetRun(ctx, task.RunID)
	if err != nil {
		return notFound(err, "run", task.RunID)
	}

	if run.Repo.String == "" || run.RepoHost.String == "" {
		return nil
	}

	repo := githost.Repo{Host: run.RepoHost.String, Path: run.Repo.String}
	hint := ""

	if host, err := gitHostOf(ctx, q, repo.Host); err == nil {
		enabled, err := reviewStatusEnabled(ctx, q, host.Kind, repo)
		if err != nil {
			return err
		}

		if !enabled {
			return nil
		}

		d, err := q.LastDispatchOfTask(ctx, task.ID)

		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return fmt.Errorf("reading the last dispatch of task %s: %w", task.ID, err)
		default:
			if result, ok := dispatchResult(d); ok {
				if r := evidenceHint(result, repo, registeredKind(ctx, q)); r != nil {
					hint = requestURL(host.Kind, *r)
				}
			}
		}
	}

	if err := q.KeepNoReviewRequest(ctx, store.KeepNoReviewRequestParams{
		TaskID: task.ID, RepoHost: repo.Host, Repo: repo.Path, Branch: pushBranchOf(task), PullRequest: hint,
		Now: now,
	}); err != nil {
		return fmt.Errorf("keeping quick task %s for its review status: %w", task.ID, err)
	}

	return nil
}

// findNoReviewPullRequests finds the pull request of each kept quick Task and queues success on its head; one no
// longer open, of a repository without a token, of a host no longer registered, without a pull request within
// the lookup window, or kept longer than reviewStatusWindow is let go.
func (s *Service) findNoReviewPullRequests(ctx context.Context, host ReviewStatusHost) error {
	q := s.read()

	kept, err := q.OpenNoReviewRequests(ctx)
	if err != nil {
		return fmt.Errorf("listing the quick tasks to find pull requests of: %w", err)
	}

	kindOf := registeredKind(ctx, q)

	var errs []error

	for _, row := range kept {
		done, err := s.findNoReview(ctx, q, host, kindOf, row)
		if err != nil {
			errs = append(errs, fmt.Errorf("finding the pull request of quick task %s: %w", row.TaskID, err))

			continue
		}

		if !done {
			continue
		}

		err = s.write(ctx, func(q *store.Queries, now int64) error {
			return q.EndNoReviewRequest(ctx, store.EndNoReviewRequestParams{
				Now: sql.NullInt64{Int64: now, Valid: true}, TaskID: row.TaskID, Since: row.Since,
			})
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("letting go of quick task %s: %w", row.TaskID, err))
		}
	}

	return errors.Join(errs...)
}

// quickHead reports whether head of branch was pushed by the quick Task taskID itself: whether it is the Task whose
// Dispatch last reported publishing that very head (dispatch_effects git_push, published_heads.go). A Task that
// continues a quick one, or is reopened on its branch, takes its pull request, and the heads it pushes need what
// its own kind needs (review rounds 2 and 3). A head no Dispatch reported, on GitLab where publish_branch does not run or where the report is
// missing, is not known to be the quick Task's: it gets no automatic status, fail closed, and the owner posts one
// by hand (owner, 2026-11-27, review round 4).
func quickHead(ctx context.Context, q *store.Queries, taskID, branch, head string) (bool, error) {
	pusher, err := q.TaskThatPushed(ctx, store.TaskThatPushedParams{Branch: branch, Sha: head})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("reading the task that pushed %s to %s: %w", head, branch, err)
	}

	if pusher.ID != taskID || pusher.Kind != "quick" {
		return false, nil
	}

	reviewable, err := q.BranchHasReviewableWork(ctx, branch)
	if err != nil {
		return false, fmt.Errorf("reading whether branch %s has work to review: %w", branch, err)
	}

	return !reviewable, nil
}

// findNoReview finds row's pull request, queues success on its open head, and says whether row is done.
func (s *Service) findNoReview(ctx context.Context, q *store.Queries, host ReviewStatusHost,
	kindOf func(string) (githost.Kind, bool), row store.NoReviewRequest,
) (bool, error) {
	now := s.clock.Now().UnixMilli()
	if now-row.Since > reviewStatusWindow.Milliseconds() {
		return true, nil
	}

	if row.PullRequest == "" && now-row.Since >= noRequestFastFor.Milliseconds() &&
		now-row.LookedAt < noRequestSlowEvery.Milliseconds() {
		return false, nil
	}

	registered, err := gitHostOf(ctx, q, row.RepoHost)
	if err != nil {
		return true, nil //nolint:nilerr // a host no longer registered is not followed
	}

	repo := githost.Repo{Host: row.RepoHost, Path: row.Repo}
	enabled, err := reviewStatusEnabled(ctx, q, registered.Kind, repo)
	if err != nil {
		return false, err
	}

	if !enabled {
		return true, nil
	}

	f := FollowedRequest{TaskID: row.TaskID, Kind: registered.Kind, Repo: repo, Branch: row.Branch}

	if row.PullRequest != "" {
		f.Hint = hintOf(row.PullRequest, repo, kindOf)
	}

	r, st, err := host.Find(ctx, f)

	switch {
	case errors.Is(err, ErrCannotFollow):
		return true, nil
	case errors.Is(err, githost.ErrNoRequest):
		err := s.write(ctx, func(q *store.Queries, now int64) error {
			return q.LookedUpNoReviewRequest(ctx, store.LookedUpNoReviewRequestParams{Now: now, TaskID: row.TaskID})
		})

		return false, err
	case err != nil:
		return false, err
	}

	url := requestURL(registered.Kind, r)
	head := strings.ToLower(st.Head)

	quick := false
	if st.Status == githost.RequestOpen && fullSHA.MatchString(head) {
		if quick, err = quickHead(ctx, q, row.TaskID, row.Branch, head); err != nil {
			return false, err
		}
	}

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		if url != row.PullRequest {
			if err := q.NoteNoReviewRequest(ctx, store.NoteNoReviewRequestParams{
				PullRequest: url, TaskID: row.TaskID,
			}); err != nil {
				return err
			}
		}

		if !quick {
			return nil
		}

		return q.QueueNoReviewStatus(ctx, store.QueueNoReviewStatusParams{
			PullRequest: url, HeadSha: head, TaskID: nullString(row.TaskID), Now: now,
		})
	})
	if err != nil {
		return false, fmt.Errorf("queueing the review status of %s: %w", url, err)
	}

	// A head that is not the quick Task's own (another Task pushed it, or no push was reported) ends it: fail closed.
	return st.Status != githost.RequestOpen || (fullSHA.MatchString(head) && !quick), nil
}

// PostReviewStatuses posts each queued status whose pull request is still open at its head, and drops the
// others. A read or post that fails leaves its status for the next pass; the errors are returned joined, after
// every one was tried.
func (s *Service) PostReviewStatuses(ctx context.Context, host ReviewStatusHost) error {
	var errs []error
	if err := s.findNoReviewPullRequests(ctx, host); err != nil {
		errs = append(errs, err)
	}

	q := s.read()

	waiting, err := q.WaitingReviewStatuses(ctx)
	if err != nil {
		return fmt.Errorf("listing the review statuses to post: %w", err)
	}

	kindOf := registeredKind(ctx, q)

	for _, row := range waiting {
		outcome, err := s.postReviewStatus(ctx, q, host, kindOf, row)
		if err != nil {
			errs = append(errs, fmt.Errorf("posting the review status of %s: %w", row.PullRequest, err))

			if wakeErr := s.emitReviewStatusErrorWake(ctx, row, err.Error()); wakeErr != nil {
				errs = append(errs, fmt.Errorf("waking for the review status of %s: %w", row.PullRequest, wakeErr))
			}

			continue
		}

		err = s.write(ctx, func(q *store.Queries, now int64) error {
			n, err := q.FinishReviewStatus(ctx, store.FinishReviewStatusParams{
				Now: sql.NullInt64{Int64: now, Valid: true}, Outcome: nullString(outcome), PullRequest: row.PullRequest,
				HeadSha: row.HeadSha, TaskID: row.TaskID, QueuedAt: row.QueuedAt, Reason: row.Reason,
			})
			if err != nil {
				return err
			}

			if n == 0 {
				return nil
			}

			return emitReviewStatusWakeTx(ctx, q, now, row, outcome, "")
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("keeping the review status of %s: %w", row.PullRequest, err))
		}
	}

	return errors.Join(errs...)
}

// emitReviewStatusErrorWake wakes the coordinator once when posting a correct review's status fails with an error,
// while leaving the queued row open to retry on later passes (issue #2837).
func (s *Service) emitReviewStatusErrorWake(ctx context.Context, row store.ReviewStatus, postErr string) error {
	if row.Reason != "correct" || !row.TaskID.Valid {
		return nil
	}

	return s.write(ctx, func(q *store.Queries, now int64) error {
		cur, err := q.ReviewStatusOfHead(ctx, store.ReviewStatusOfHeadParams{
			PullRequest: row.PullRequest, HeadSha: row.HeadSha,
		})
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}

		if err != nil {
			return fmt.Errorf("reading the review status of %s: %w", row.PullRequest, err)
		}

		if cur.DoneAt.Valid || cur.TaskID != row.TaskID || cur.QueuedAt != row.QueuedAt || cur.Reason != row.Reason {
			return nil
		}

		return emitReviewStatusWakeTx(ctx, q, now, row, "", postErr)
	})
}

// emitReviewStatusWakeTx emits the deferred wake for a correct review after PostReviewStatuses finishes or fails
// posting its commit status (issue #2837).
func emitReviewStatusWakeTx(ctx context.Context, q *store.Queries, now int64, row store.ReviewStatus,
	outcome, postErr string,
) error {
	if row.Reason != "correct" || !row.TaskID.Valid {
		return nil
	}

	checkOutcome := ""
	if outcome == statusPosted {
		checkOutcome = statusPosted
	}

	woken, err := q.HasReviewStatusWake(ctx, store.HasReviewStatusWakeParams{
		TaskID: row.TaskID.String, HeadSha: row.HeadSha, QueuedAt: row.QueuedAt, Outcome: checkOutcome,
	})
	if err != nil {
		return fmt.Errorf("checking the review status wake of %s: %w", row.TaskID.String, err)
	}

	if woken {
		return nil
	}

	task, err := q.GetTask(ctx, row.TaskID.String)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("reading the review task %s: %w", row.TaskID.String, err)
	}

	run, err := q.GetRun(ctx, task.RunID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("reading the review run %s: %w", task.RunID, err)
	}

	if RunStatus(run.Status) != RunOpen {
		return nil
	}

	payload := map[string]any{
		"kind":         string(EscalationReviewStatus),
		"pull_request": row.PullRequest,
		"head":         row.HeadSha,
		"queued_at":    row.QueuedAt,
		"outcome":      outcome,
		"review":       reviewSnapshot(task.ID, row.PullRequest, row.Reason, task.Result.String),
	}
	if postErr != "" {
		payload["error"] = postErr
	}

	return emit(ctx, q, now, event{
		kind: EventEscalation, run: task.RunID, task: task.ID, payload: payload,
	})
}

// postReviewStatus reads row's pull request and posts its status, and says what became of it.
func (s *Service) postReviewStatus(ctx context.Context, q *store.Queries, host ReviewStatusHost,
	kindOf func(string) (githost.Kind, bool), row store.ReviewStatus,
) (string, error) {
	if s.clock.Now().UnixMilli()-row.QueuedAt > reviewStatusWindow.Milliseconds() {
		return statusExpired, nil
	}

	kind := githost.GitHub

	request, ok := githost.ParseRequest(row.PullRequest, func(h string) (githost.Kind, bool) {
		resolved, known := kindOf(h)
		kind = resolved

		return resolved, known
	})
	if !ok {
		return statusUnfollowed, nil
	}

	enabled, err := reviewStatusEnabled(ctx, q, kind, request.Repo)
	if err != nil {
		return "", err
	}

	if !enabled {
		return statusUnfollowed, nil
	}

	st, err := host.Read(ctx, kind, request)

	switch {
	case errors.Is(err, ErrCannotFollow):
		return statusUnfollowed, nil
	case err != nil:
		return "", err
	case st.Status != githost.RequestOpen:
		return statusClosed, nil
	}

	head := strings.ToLower(st.Head)
	if head != row.HeadSha {
		return statusMoved, nil
	}

	var task store.Task
	if row.TaskID.Valid {
		if task, err = q.GetTask(ctx, row.TaskID.String); err != nil {
			return "", notFound(err, "task", row.TaskID.String)
		}
	} else {
		// A branch may have gained a worker since the delivery queued the exemption.
		if st.Branch == "" {
			return "", errors.New("the GitHub pull request has no head branch")
		}

		taskID, _, err := reviewTaskOfGitHubHead(ctx, q, request.Repo.Path, st.Branch, head)
		if err != nil {
			return "", err
		}
		if taskID != "" {
			return statusSuperseded, nil
		}
	}

	if row.Reason == "quick" {
		quick, err := quickHead(ctx, q, task.ID, pushBranchOf(task), head)
		if err != nil {
			return "", err
		}

		if !quick {
			return statusSuperseded, nil
		}
	}

	// Re-check right before posting in case the switch was turned off while host.Read was in flight (issue #2284).
	enabled, err = reviewStatusEnabled(ctx, q, kind, request.Repo)
	if err != nil {
		return "", err
	}

	if !enabled {
		return statusUnfollowed, nil
	}

	// Auto-merge goes before the status: a status that passes the head may let the host merge it at once.
	merge, err := s.outsideAutoMerge(ctx, q, host, kind, request, row, st, task)
	if err != nil {
		return "", err
	}

	// The comments go first: a status posted is not posted again, and comments that failed are tried on the next pass.
	if err := postReviewComments(ctx, q, host, kind, row, request, head, task, merge); err != nil {
		return "", err
	}
	state, description := reviewStatusOf(kind, row.Reason, task)

	err = host.Post(ctx, ReviewStatus{
		PullRequest: row.PullRequest, Kind: kind, Request: request, Head: head, State: state,
		Description: description, TaskID: row.TaskID.String,
	})

	switch {
	case errors.Is(err, ErrCannotFollow):
		return statusUnfollowed, nil
	case err != nil:
		return "", err
	}

	return statusPosted, nil
}

// reviewStatusOf is the state and description a reason gives: the reviewer Task's verdict, or why none is needed.
func reviewStatusOf(kind githost.Kind, reason string, task store.Task) (githost.StatusState, string) {
	switch reason {
	case "correct":
		return githost.StatusSuccess, "correct: reviewed by Task " + task.ID
	case "quick":
		return githost.StatusSuccess, "no review needed: quick Task " + task.ID
	case "unreviewed":
		// No reviewer Task could be made for it (issue #2262): it waits, never passes unreviewed.
		return githost.StatusPending, "waiting for review: none could start"
	case "pending":
		return githost.StatusPending, "waiting for review"
	}

	finding := firstFinding(task.Result.String)
	if finding == "" {
		finding = "see review Task " + task.ID
	}

	state := githost.StatusFailure
	if kind == githost.GitHub && reason == "blocked" {
		state = githost.StatusPending
	}

	return state, reason + ": " + finding
}

// postReviewComments posts a verdict's comments on a GitHub pull request, with merge, what was done of its auto-merge,
// in its summary; a repository the GitHub App does not cover gets none.
func postReviewComments(ctx context.Context, q *store.Queries, host ReviewStatusHost, kind githost.Kind,
	row store.ReviewStatus,
	request githost.Request, head string, task store.Task, merge string,
) error {
	switch {
	case host.Review == nil || kind != githost.GitHub || !reviewerProfile(task.Profile):
		return nil
	case row.Reason != "correct" && row.Reason != "incorrect" && row.Reason != "blocked":
		return nil
	}

	ledger, err := reviewLedger(ctx, q, row.PullRequest, task.ID)
	if err != nil {
		return err
	}

	c := reviewCommentsOf(row.PullRequest, request, head, row.Reason, task, ledger)
	c.Summary = withAutoMerge(c.Summary, merge)

	err = host.Review(ctx, c)
	if errors.Is(err, ErrCannotFollow) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("posting the review of task %s: %w", task.ID, err)
	}

	return nil
}

// The fields a reviewer's summary starts with (deploy/profiles/reviewer.yaml), which are not findings.
var reviewSummaryFields = []string{"verdict", "head", "evidence", "merge state", "mergeable", "checks"}

// firstFinding is a review summary's first finding: its "Findings:" field, else the first line under a
// "Findings" heading, else the first line of prose before any heading (a blocked review says there what
// stopped it). Markdown emphasis and list marks are dropped.
func firstFinding(text string) string {
	if v := reviewField(text, "Findings"); v != "" {
		return plainFinding(v)
	}

	lines := strings.Split(text, "\n")

	for i, line := range lines {
		if !findingsHeading(line) {
			continue
		}

		for _, next := range lines[i+1:] {
			if strings.TrimSpace(next) != "" {
				return plainFinding(next)
			}
		}
	}

	for _, line := range lines {
		line = strings.TrimSpace(line)

		switch {
		case line == "":
			continue
		case strings.HasPrefix(line, "#"):
			return ""
		case summaryField(line):
			continue
		default:
			return plainFinding(line)
		}
	}

	return ""
}

func findingsHeading(line string) bool {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "#") && !strings.HasPrefix(line, "**") {
		return false
	}

	return strings.EqualFold(strings.Trim(line, "#*: \t"), "findings")
}

func summaryField(line string) bool {
	key, _, ok := strings.Cut(strings.TrimLeft(line, "-* "), ":")
	if !ok {
		return false
	}

	key = strings.ToLower(strings.Trim(key, "* "))
	for _, field := range reviewSummaryFields {
		if key == field {
			return true
		}
	}

	return false
}

func plainFinding(line string) string {
	line = strings.TrimSpace(line)
	line = strings.TrimLeft(line, "-*+ ")
	line = strings.ReplaceAll(line, "**", "")

	return strings.Join(strings.Fields(line), " ")
}
