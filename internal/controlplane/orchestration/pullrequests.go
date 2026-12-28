package orchestration

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// Following a pull request after its Task (issue #1053). A worker that turned the host's auto-merge on, pinned to
// its head, finishes without waiting for CI (node/runner's prompt). Auto-merge lands the head once it is ready;
// what can still go wrong after the Task succeeded is a conflict with the base or a required check that fails,
// and then nothing lands. So the control plane follows such a pull request, as pstack's watcher follows an armed
// pull request until it reads merged (skills/poteto-mode/playbooks/shipping.md:8-9; scripts/watch-pr/
// policy.ts:59-140 reads merged, closed, a conflict and failed checks, every 60 s by default, cli.ts:110). A
// conflict comes before CI, and a flake earns one fresh build that the author gives it, as pstack's babysit does
// (babysit.md:8); the author is sent a follow-up on its succeeded Task, the existing path for more work on it
// (followups.go). Merged or closed wakes the coordinator, which then finishes the Run or decides. Each Dispatch's
// report is settled once: a follow-up's new Dispatch reports again.
//
// The pull request is found by the Task's branch at the host, not by a sentence in the worker's summary (issue
// #1168), as Coder's gitsync resolves a chat's pull request from its branch (coderd/x/gitsync/gitsync.go:282-343)
// and Orca, t3code and Hermes find one by its head branch. The pull requests the worker's evidence names are
// hints, read first and dropped when the head branch is another that has its own; with none on the branch one is
// kept, and those in other repositories of the Run's host are followed too, beside the branch's, a Dispatch having
// as many as its report names (issue #2278: workers on GitLab push branches they name, and a Task may open one in
// each of two repositories). What was found is kept (pull_request_lookups), as Coder keeps the URL, so a pull
// request that merged, and is no longer open on its branch, is still read. Whether auto-merge is armed is read from
// the host too: a conflict or a failed check is sent to the author only then, as before only a
// pull request left with auto-merge on was followed; a merge or a close wakes the coordinator either way.

// Looking up a branch's pull request: a branch without one yet is looked up again every lookUpEvery for
// lookUpWindow from its first lookup, then dropped, as Coder's gitsync retries a branch without a pull request
// every 15 s for 2 minutes (NoPRBackoff, NoPRRetryWindow; coderd/x/gitsync/worker.go:38-53).
const (
	LookUpEvery  = 15 * time.Second
	lookUpWindow = 2 * time.Minute
	// summaryCreatedSkew absorbs second-level RFC 3339 rounding and minor NTP drift when checking whether a pull
	// request named only in a stored report's summary was created during the Task's dispatch (issue #2278).
	summaryCreatedSkew = 5 * time.Second
)

// PullRequestState is the last state read of a Task's pull request (issue #1887; Orca HostedReviewState, t3code
// snapshot): status (open, draft, merged, closed), checks rollup (passing, failing, pending, none), review decision,
// and when it was last read from the host.
type PullRequestState struct {
	URL            string
	Number         int
	Status         string
	Checks         string
	ReviewDecision string
	ReadAt         *time.Time
}

// PullRequestOfDispatch returns the last recorded pull request state for a Dispatch, or false when none was read yet.
func (s *Service) PullRequestOfDispatch(ctx context.Context, dispatchID string) (PullRequestState, bool, error) {
	row, err := s.read().PullRequestLookupOf(ctx, dispatchID)
	if errors.Is(err, sql.ErrNoRows) {
		return PullRequestState{}, false, nil
	}

	if err != nil {
		return PullRequestState{}, false, fmt.Errorf("reading pull request state of dispatch %s: %w", dispatchID, err)
	}

	pr := pullRequestStateFromLookup(row)
	if pr == nil {
		return PullRequestState{}, false, nil
	}

	return *pr, true, nil
}

func pullRequestStateFromLookup(row store.PullRequestLookup) *PullRequestState {
	if row.Url == "" || row.State == "" {
		return nil
	}

	out := &PullRequestState{
		URL:            row.Url,
		Number:         pullRequestNumber(row.Url),
		Status:         row.State,
		Checks:         row.Checks,
		ReviewDecision: row.ReviewDecision,
		ReadAt:         optionalTime(row.ReadAt),
	}
	if out.Checks == "" {
		out.Checks = "none"
	}

	return out
}

// pullRequestNumber extracts the pull/merge request number from its canonical URL (/pull/N or /merge_requests/N).
func pullRequestNumber(rawURL string) int {
	for _, marker := range []string{"/pull/", "/merge_requests/"} {
		_, after, ok := strings.Cut(rawURL, marker)
		if !ok {
			continue
		}

		digits, _, _ := strings.Cut(after, "/")
		digits, _, _ = strings.Cut(digits, "?")
		digits, _, _ = strings.Cut(digits, "#")

		if n, err := strconv.Atoi(digits); err == nil && n > 0 {
			return n
		}
	}

	return 0
}

// requestStatusOf maps a host's RequestState to the HostedReviewState status: open, draft, merged, or closed.
func requestStatusOf(st githost.RequestState) string {
	switch st.Status {
	case githost.RequestMerged:
		return "merged"
	case githost.RequestClosed:
		return "closed"
	default:
		if st.Draft {
			return "draft"
		}

		return "open"
	}
}

// requestChecksOf maps a host's RequestState checks to passing, failing, pending, or none.
func requestChecksOf(st githost.RequestState) string {
	switch {
	case len(st.Failing) > 0 || len(st.Failed) > 0:
		return "failing"
	case len(st.Pending) > 0:
		return "pending"
	case st.Checks > 0:
		return "passing"
	default:
		return "none"
	}
}

// recordPullRequestState persists the latest host-read state on pull_request_lookups and emits EventPullRequestState
// when status, checks, or review_decision changed, so the Work board and Task panel update live over SSE.
func (s *Service) recordPullRequestState(ctx context.Context, runID, taskID, dispatchID, url string,
	st githost.RequestState, partial bool,
) error {
	status := requestStatusOf(st)
	checks := requestChecksOf(st)
	review := string(st.ReviewDecision)
	if partial {
		checks = ""
		review = ""
	}

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		return recordPullRequestStateTx(ctx, q, now, runID, taskID, dispatchID, url, status, checks, review,
			strings.ToLower(st.Head))
	})
	if err != nil {
		return fmt.Errorf("recording pull request state of task %s: %w", taskID, err)
	}

	return nil
}

func recordPullRequestStateTx(ctx context.Context, q *store.Queries, now int64,
	runID, taskID, dispatchID, url, status, checks, review, head string,
) error {
	prev, err := q.PullRequestLookupAt(ctx, store.PullRequestLookupAtParams{DispatchID: dispatchID, Url: url})
	hadPrev := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("reading previous pull request state of dispatch %s: %w", dispatchID, err)
	}

	if err := q.RecordPullRequestState(ctx, store.RecordPullRequestStateParams{
		DispatchID:     dispatchID,
		Url:            url,
		Now:            now,
		State:          status,
		Checks:         checks,
		ReviewDecision: review,
		ReadAt:         sql.NullInt64{Int64: now, Valid: true},
		Head:           head,
	}); err != nil {
		return err
	}

	if err := q.ForgetEmptyPullRequestLookup(ctx, dispatchID); err != nil {
		return err
	}

	effChecks := checks
	effReview := review
	if checks == "" && hadPrev {
		effChecks = prev.Checks
		effReview = prev.ReviewDecision
	}

	if effChecks == "" {
		effChecks = "none"
	}

	changed := !hadPrev || prev.State != status || prev.Checks != effChecks || prev.ReviewDecision != effReview
	if !changed {
		return nil
	}

	payload := map[string]any{
		"url":    url,
		"status": status,
		"checks": effChecks,
	}
	if effReview != "" {
		payload["review_decision"] = effReview
	}

	return emit(ctx, q, now, event{
		kind: EventPullRequestState, run: runID, task: taskID, dispatch: dispatchID, payload: payload,
	})
}

// FollowedRequest is a pull request the control plane follows: the one on the branch of a succeeded Task, by its
// last Dispatch. Hint is the pull request read first: the one found before (Found), else the one the worker's
// evidence names; with none the branch is looked up. URL, Request and Head are what was read, once it was.
type FollowedRequest struct {
	TaskID     string
	RunID      string
	DispatchID string
	Kind       githost.Kind
	Repo       githost.Repo
	Branch     string
	Hint       *githost.Request
	Found      bool
	URL        string
	Request    githost.Request
	Head       string
	// Base and MergeCommit are, once it merged, the branch it merged into and the commit its merge made there
	// (issue #1780): the Run then waits for the CI on that branch at that commit (mergedci.go).
	Base        string
	MergeCommit string

	lookedUp bool
	// summaryOnly says Hint came only from a stored report's summary, not from pull_request_lookups or structured
	// evidence; FollowPullRequests verifies that this Task opened or pushed it before noting or reviewing it
	// (issue #2278).
	summaryOnly bool
	// readAt is when the host was asked, in Unix milliseconds: what the store learned after it makes the read stale
	// (issue #1801).
	readAt int64
	// ended: f is the pull request of a Task that ended failed or canceled, read for the step after a correct verdict
	// (issue #2804).
	ended bool
	// prEventsRead and prEvents record how many pull_request escalations the Dispatch had when the host was asked:
	// a new one written meanwhile (such as closed then reopened by the App) makes the read stale (issue #1843).
	prEventsRead bool
	prEvents     int
}

// PullRequestOutcome is what settling a followed pull request did.
type PullRequestOutcome string

// The outcomes of a followed pull request.
const (
	// PullRequestPending: still open and nothing wrong yet, or auto-merge is not armed; it is read again later.
	PullRequestPending PullRequestOutcome = "pending"
	// PullRequestMerged and PullRequestClosed: it is no longer open; the coordinator is woken.
	PullRequestMerged PullRequestOutcome = "merged"
	PullRequestClosed PullRequestOutcome = "closed"
	// PullRequestConflict and PullRequestFailed: the author was sent a follow-up, or the coordinator is told
	// why none could be sent.
	PullRequestConflict PullRequestOutcome = "conflict"
	PullRequestFailed   PullRequestOutcome = "failed"
	// PullRequestUnfollowed: the control plane cannot read it (no token for its repository); its worker waited
	// for its checks itself, and the coordinator is told once (review round 2).
	PullRequestUnfollowed PullRequestOutcome = "unfollowed"
	// PullRequestReopened: a pull request settled closed is open again and is followed again (issue #1802).
	PullRequestReopened PullRequestOutcome = "reopened"
	// PullRequestGone: the Run, the Task or its report moved on while the host was read; nothing was written.
	PullRequestGone PullRequestOutcome = "gone"
)

// ErrCannotFollow says the control plane cannot read a followed pull request: it holds no token for its
// repository, whose worker used the node's own login.
var ErrCannotFollow = errors.New("the control plane holds no token for the repository")

// PullRequestsToFollow lists the pull requests to read: of each succeeded, non-review Task of an open Run with a
// repository, by its last Dispatch, not settled yet, whose pull request was found, or that is still within its
// lookup window. With found false, those whose pull request was found are left out: a pass every LookUpEvery
// looks up the branches without one, and the minute's pass reads them all.
func (s *Service) PullRequestsToFollow(ctx context.Context, found bool) ([]FollowedRequest, error) {
	q := s.read()
	now := s.clock.Now().UnixMilli()

	tasks, err := q.SucceededTasksOfOpenRuns(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the succeeded tasks of open runs: %w", err)
	}

	runs := map[string]store.Run{}

	var out []FollowedRequest

	for _, task := range tasks {
		run, ok := runs[task.RunID]
		if !ok {
			if run, err = q.GetRun(ctx, task.RunID); err != nil {
				return nil, notFound(err, "run", task.RunID)
			}

			runs[task.RunID] = run
		}

		follow, err := s.followedRequestsOf(ctx, q, run, task, now)
		if err != nil {
			return nil, err
		}

		for _, f := range follow {
			if found || !f.Found {
				out = append(out, f)
			}
		}
	}

	return out, nil
}

// followedRequestsOf lists what to read of task's last Dispatch: each pull request found for it or named by its
// report, unless already settled, and, with none of the Run's repository, its branch's within the lookup window. A pull request of the Run's
// repository is read with the Task's branch: the branch's own one wins over a report naming another, and the named
// one is kept when the branch has none, as when the worker pushed a branch it named itself (issue #2278). One in
// another repository of the Run's host is read by its URL, with that repository's Connection (issue #2278).
func (s *Service) followedRequestsOf(ctx context.Context, q *store.Queries, run store.Run,
	task store.SucceededTasksOfOpenRunsRow, now int64,
) ([]FollowedRequest, error) {
	if reviewerProfile(task.Profile) || run.Repo.String == "" || run.RepoHost.String == "" {
		return nil, nil
	}

	d, err := q.LastDispatchOfTask(ctx, task.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("reading the last dispatch of task %s: %w", task.ID, err)
	}

	host, err := gitHostOf(ctx, q, run.RepoHost.String)
	if err != nil {
		return nil, nil //nolint:nilerr // a host no longer registered is not followed
	}

	kindOf := registeredKind(ctx, q)
	repo := githost.Repo{Host: run.RepoHost.String, Path: run.Repo.String}
	base := FollowedRequest{
		TaskID: task.ID, RunID: task.RunID, DispatchID: d.ID, Kind: host.Kind, Repo: repo,
		Branch: TaskPushBranch(task.ID, task.PushBranch.String),
	}

	lookups, err := q.PullRequestLookupsOf(ctx, d.ID)
	if err != nil {
		return nil, fmt.Errorf("reading the pull requests found for task %s: %w", task.ID, err)
	}

	var (
		named        []githost.Request
		summaryNamed []githost.Request
	)

	if result, ok := dispatchResult(d); ok {
		named = evidenceRequests(result, repo, kindOf)
		summaryNamed = summaryRequests(result.Summary, repo, kindOf)
	}

	// The pull requests to read, found ones first; of the Run's repository, a named one only while none was found.
	// URLs named only in a stored summary are checked separately (summaryOnly) and verified on read before they
	// are noted or reviewed (issue #2278).
	type candidate struct {
		req         githost.Request
		found       bool
		summaryOnly bool
	}

	var (
		candidates []candidate
		seen       = map[string]bool{}
		foundHere  = false
	)

	add := func(r githost.Request, found, summaryOnly bool) {
		key := strings.ToLower(requestURL(host.Kind, r))
		if key == "" || seen[key] {
			return
		}

		if summaryOnly && s.isSummaryRejected(d.ID, key) {
			return
		}

		seen[key] = true
		candidates = append(candidates, candidate{req: r, found: found, summaryOnly: summaryOnly})
	}

	for _, l := range lookups {
		if r := requestOnHost(l.Url, repo, kindOf); r != nil {
			foundHere = foundHere || r.Repo == repo
			add(*r, true, false)
		}
	}

	for _, r := range named {
		if r.Repo != repo || !foundHere {
			add(r, false, false)
		}
	}

	for _, r := range summaryNamed {
		add(r, false, true)
	}

	var out []FollowedRequest

	for _, c := range candidates {
		url := requestURL(host.Kind, c.req)

		settled, err := q.PullRequestEscalationOf(ctx, store.PullRequestEscalationOfParams{
			TaskID: nullString(task.ID), DispatchID: nullString(d.ID), Url: url,
		})
		if err != nil {
			return nil, fmt.Errorf("reading what task %s's pull request %s did: %w", task.ID, url, err)
		}

		if settled > 0 {
			continue
		}

		f := base
		f.Hint, f.Found, f.lookedUp, f.summaryOnly = &c.req, c.found, c.found, c.summaryOnly

		if c.req.Repo != repo || c.summaryOnly {
			f.Repo, f.Branch = c.req.Repo, ""
		}

		out = append(out, f)
	}

	if slices.ContainsFunc(candidates, func(c candidate) bool { return c.req.Repo == repo && !c.summaryOnly }) {
		return out, nil
	}

	// None of the Run's repository is known yet: its branch is looked up too, beside those of other repositories,
	// as the worker opens its own on the branch it was given (node/runner's prompt).
	if !slices.ContainsFunc(candidates, func(c candidate) bool { return !c.summaryOnly }) {
		settled, err := q.PullRequestEscalationOf(ctx, store.PullRequestEscalationOfParams{
			TaskID: nullString(task.ID), DispatchID: nullString(d.ID),
		})
		if err != nil {
			return nil, fmt.Errorf("reading what task %s's pull request did: %w", task.ID, err)
		}

		if settled > 0 {
			return nil, nil
		}
	}

	lookup, err := q.PullRequestLookupOf(ctx, d.ID)

	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return nil, fmt.Errorf("reading the pull request found for task %s: %w", task.ID, err)
	case now-lookup.Since > lookUpWindow.Milliseconds():
		return out, nil
	default:
		base.lookedUp = true
	}

	return append(out, base), nil
}

// evidenceHint is the one pull request of the Run's repository a report's evidence names, if it names one.
func evidenceHint(result Result, repo githost.Repo, kindOf func(string) (githost.Kind, bool)) *githost.Request {
	var hint *githost.Request

	for _, e := range result.Evidence {
		if e.Kind != "pull_request" && e.Kind != "merge_request" {
			continue
		}

		r := hintOf(e.Ref, repo, kindOf)
		if r == nil {
			continue
		}

		if hint != nil && *hint != *r {
			return nil
		}

		hint = r
	}

	return hint
}

// evidenceRequests are the pull requests a report's evidence names on the host of repo, in any of its repositories
// (issue #2278), each once. New reports are required by finish (node/workertools) to list every PR/MR they opened
// in evidence; stored reports that named one only in summary are recovered via summaryRequests and verified against
// host and dispatch evidence before following.
func evidenceRequests(result Result, repo githost.Repo, kindOf func(string) (githost.Kind, bool)) []githost.Request {
	var out []githost.Request

	for _, e := range result.Evidence {
		if e.Kind != "pull_request" && e.Kind != "merge_request" {
			continue
		}

		if r := requestOnHost(e.Ref, repo, kindOf); r != nil && !slices.Contains(out, *r) {
			out = append(out, *r)
		}
	}

	return out
}

// summaryRequests are the pull requests named by full URL in a stored report's summary on the host of repo, each
// once. They are only followed after taskOwnsSummaryRequest verifies that the Task opened or pushed them (issue
// #2278).
func summaryRequests(summary string, repo githost.Repo, kindOf func(string) (githost.Kind, bool)) []githost.Request {
	var out []githost.Request

	for _, raw := range reviewURL.FindAllString(summary, -1) {
		ref := strings.TrimRight(raw, ".,;:!?")
		if r := requestOnHost(ref, repo, kindOf); r != nil && !slices.Contains(out, *r) {
			out = append(out, *r)
		}
	}

	return out
}

func summaryRejectKey(dispatchID, url string) string {
	return dispatchID + "\x00" + strings.ToLower(url)
}

func (s *Service) isSummaryRejected(dispatchID, url string) bool {
	_, ok := s.summaryRejected.Load(summaryRejectKey(dispatchID, url))
	return ok
}

func (s *Service) noteSummaryRejected(dispatchID, url string) {
	if url == "" {
		return
	}

	s.summaryRejected.Store(summaryRejectKey(dispatchID, url), struct{}{})
}

// taskOwnsSummaryRequest decides whether a pull request named only in a stored report's summary was opened or
// pushed by the Task, as opposed to merely cited (issue #2278). It uses objective evidence from the control plane
// and the host rather than parsing prose:
//  1. Head branch matches the Task's push branch or a completed git_push effect of the Task (branch matching, as in
//     Coder gitsync / Orca / t3code / Hermes, issue #1168).
//  2. Head commit matches a completed git_push effect or a commit entry in the report's evidence.
//  3. The PR/MR was created during the Task's execution window by the git account of the worker's Connection
//     (inference for stored reports of shell-pushed MRs in other repositories where no git_push effect exists),
//     provided its head branch and commit do not belong to another Task (issue #2347).
func (s *Service) taskOwnsSummaryRequest(ctx context.Context, f FollowedRequest, st githost.RequestState,
) (bool, error) {
	q := s.read()

	task, err := q.GetTask(ctx, f.TaskID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("reading task %s to verify summary pull request: %w", f.TaskID, err)
	}

	d, err := q.GetDispatch(ctx, f.DispatchID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("reading dispatch %s to verify summary pull request: %w", f.DispatchID, err)
	}

	if branch := pushBranchOf(task); st.Branch != "" && branch != "" && st.Branch == branch {
		return true, nil
	}

	head := strings.ToLower(st.Head)

	heads, err := q.ListTaskPublishedHeads(ctx, f.TaskID)
	if err != nil {
		return false, fmt.Errorf("reading published heads of task %s: %w", f.TaskID, err)
	}

	for _, h := range heads {
		if st.Branch != "" && h.Branch != "" && st.Branch == h.Branch {
			return true, nil
		}

		if head != "" && h.Sha != "" && strings.EqualFold(head, h.Sha) {
			return true, nil
		}
	}

	if result, ok := dispatchResult(d); ok && head != "" {
		for _, e := range result.Evidence {
			if e.Kind != "commit" {
				continue
			}

			ref := strings.ToLower(strings.TrimSpace(e.Ref))
			if len(ref) >= 7 && strings.HasPrefix(head, ref) {
				return true, nil
			}
		}
	}

	createdAt, ok := parseTimestamp(st.CreatedAt)
	if !ok {
		return false, nil
	}

	startMs := d.CreatedAt
	if d.StartedAt.Valid {
		startMs = d.StartedAt.Int64
	}

	if _, prevErr := q.PreviousDispatchOfTask(ctx, d.ID); prevErr == nil {
		startMs = task.CreatedAt
	} else if !errors.Is(prevErr, sql.ErrNoRows) {
		return false, fmt.Errorf("reading previous dispatch of task %s: %w", task.ID, prevErr)
	}

	endMs := d.UpdatedAt
	if d.SettledAt.Valid {
		endMs = d.SettledAt.Int64
	}

	windowStart := time.UnixMilli(startMs).Add(-summaryCreatedSkew)
	windowEnd := time.UnixMilli(endMs).Add(summaryCreatedSkew)
	if createdAt.Before(windowStart) || createdAt.After(windowEnd) {
		return false, nil
	}

	workerAccount, err := s.workerGitAccount(ctx, f.RunID, f.Repo)
	if err != nil {
		return false, err
	}

	if workerAccount != "" && (st.Author == "" || !strings.EqualFold(st.Author, workerAccount)) {
		return false, nil
	}

	otherOwns, err := anotherTaskOwnsHead(ctx, q, f, st.Branch, head)
	if err != nil {
		return false, err
	}

	return !otherOwns, nil
}

// anotherTaskOwnsHead reports whether branch or head belongs to another Task's push branch or completed git_push
// effects, so a concurrent Task sharing the same git account cannot claim a cited PR/MR under rule 3 (issue #2347).
func anotherTaskOwnsHead(ctx context.Context, q *store.Queries, f FollowedRequest, branch, head string) (bool, error) {
	if otherID, ok := strings.CutPrefix(branch, "hyp/"); ok && otherID != "" && otherID != f.TaskID {
		other, err := q.GetTask(ctx, otherID)
		if err == nil && pushBranchOf(other) == branch {
			return true, nil
		}

		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, fmt.Errorf("reading task %s to check branch ownership: %w", otherID, err)
		}
	}

	if branch == "" && head == "" {
		return false, nil
	}

	owned, err := q.AnotherTaskOwnsBranchOrCommit(ctx, store.AnotherTaskOwnsBranchOrCommitParams{
		TaskID:   f.TaskID,
		RunID:    f.RunID,
		RepoHost: f.Repo.Host,
		Branch:   branch,
		Sha:      head,
	})
	if err != nil {
		return false, fmt.Errorf("checking whether another task owns %s (%s): %w", branch, head, err)
	}

	return owned, nil
}

// workerGitAccount returns the git host username/login of the Connection used for repo (falling back to the Run's
// repository Connection when repo is not separately registered on a multi-connection host).
func (s *Service) workerGitAccount(ctx context.Context, runID string, repo githost.Repo) (string, error) {
	conn, ok, err := s.ConnectionFor(ctx, repo.Host, repo.Path)
	if err != nil {
		return "", err
	}

	if ok {
		if account := cmp.Or(conn.GitName, conn.Account); account != "" {
			return account, nil
		}
	}

	run, err := s.read().GetRun(ctx, runID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}

		return "", fmt.Errorf("reading run %s for worker git account: %w", runID, err)
	}

	if run.Repo.String == "" || strings.EqualFold(run.Repo.String, repo.Path) {
		return "", nil
	}

	conn, ok, err = s.ConnectionFor(ctx, repo.Host, run.Repo.String)
	if err != nil || !ok {
		return "", err
	}

	return cmp.Or(conn.GitName, conn.Account), nil
}

func parseTimestamp(raw string) (time.Time, bool) {
	if raw == "" {
		return time.Time{}, false
	}

	t, err := time.Parse(time.RFC3339Nano, raw)

	return t, err == nil
}

// hintOf reads a pull request's URL, kept only when it is of repo.
func hintOf(ref string, repo githost.Repo, kindOf func(string) (githost.Kind, bool)) *githost.Request {
	r := requestOnHost(ref, repo, kindOf)
	if r == nil || r.Repo != repo {
		return nil
	}

	return r
}

// requestOnHost reads a pull request's URL, kept only when it is on repo's host; one of repo itself names it as repo
// does, as GitHub compares repository paths without case.
func requestOnHost(ref string, repo githost.Repo, kindOf func(string) (githost.Kind, bool)) *githost.Request {
	r, ok := githost.ParseRequest(ref, kindOf)
	if !ok || !strings.EqualFold(r.Repo.Host, repo.Host) {
		return nil
	}

	r.Repo.Host = repo.Host
	if strings.EqualFold(r.Repo.Path, repo.Path) {
		r.Repo.Path = repo.Path
	}

	return &r
}

// dispatchResult is the report a Dispatch ended with; false when it has none that can be read.
func dispatchResult(d store.Dispatch) (Result, bool) {
	var result Result

	return result, d.Result.Valid && json.Unmarshal([]byte(d.Result.String), &result) == nil
}

// SettlePullRequest acts on what was read of a followed pull request: nothing while it is open and fine; a
// follow-up to its author on a conflict, else on a failed required check; and, for every outcome but pending, one
// pull_request escalation on its Dispatch, which wakes the coordinator and marks it settled.
func (s *Service) SettlePullRequest(ctx context.Context, f FollowedRequest, st githost.RequestState,
) (PullRequestOutcome, error) {
	outcome, what, note := settling(f, st)
	if outcome == PullRequestPending {
		return outcome, nil
	}

	if outcome == PullRequestMerged {
		f.Base, f.MergeCommit = st.Base, strings.ToLower(st.MergeCommit)
	}

	return s.settlePullRequest(ctx, f, outcome, what, note)
}

// settlePullRequest writes, in one transaction, the follow-up a note asks for and the escalation that says what happened, so
// a stop between them cannot keep one without the other (review round 2). It first reads again what the pass
// read before the host answered: a Run that is no longer open, a Task that is no longer succeeded, a newer
// Dispatch, or a report already settled settles nothing (PullRequestGone).
func (s *Service) settlePullRequest(ctx context.Context, f FollowedRequest, outcome PullRequestOutcome,
	what, note string,
) (PullRequestOutcome, error) {
	gone := false

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		current, err := stillFollowed(ctx, q, f)
		if err != nil || !current {
			gone = err == nil

			return err
		}

		payload := map[string]any{
			"kind": string(EscalationPullRequest), "state": string(outcome), "pull_request": f.URL, "head": f.Head,
			"reason": what,
		}

		if f.MergeCommit != "" && f.Base != "" {
			payload["base"], payload["merge_commit"] = f.Base, f.MergeCommit
			// The repository whose CI is waited on, when not the Run's (issue #2278; mergedci.go).
			if f.Repo.Path != "" {
				payload["repo"] = f.Repo.Path
			}
		}

		if note != "" {
			reminder, err := headReminder(ctx, q, f.URL, f.Head)
			if err != nil {
				return err
			}

			fid := s.newID("fup")

			switch err := s.followUpIn(ctx, q, now, f.TaskID, AddressCoordinator, fid, note+reminder); {
			case err == nil:
				payload["follow_up"] = fid
			case errors.Is(err, ErrConflict):
				// Refused (the worker's conversation closed): the coordinator decides. A refusal writes nothing.
				payload["follow_up_refused"] = err.Error()
			default:
				return err
			}
		}

		if outcome == PullRequestMerged {
			if err := s.inbox.CloseMergedReviewStallsTx(ctx, q, now, f.URL); err != nil {
				return err
			}
		}

		return emit(ctx, q, now, event{
			kind: EventEscalation, run: f.RunID, task: f.TaskID, dispatch: f.DispatchID, payload: payload,
		})
	})
	if err != nil {
		return outcome, fmt.Errorf("recording what the pull request of task %s did: %w", f.TaskID, err)
	}

	if gone {
		return PullRequestGone, nil
	}

	return outcome, nil
}

// stillFollowed reports whether f is still to be settled, inside the transaction that settles it.
func stillFollowed(ctx context.Context, q *store.Queries, f FollowedRequest) (bool, error) {
	task, err := q.GetTask(ctx, f.TaskID)
	if err != nil {
		return false, notFound(err, "task", f.TaskID)
	}

	run, err := q.GetRun(ctx, task.RunID)
	if err != nil {
		return false, notFound(err, "run", task.RunID)
	}

	if RunStatus(run.Status) != RunOpen || TaskStatus(task.Status) != TaskSucceeded {
		return false, nil
	}

	d, err := q.LastDispatchOfTask(ctx, f.TaskID)
	if err != nil {
		return false, fmt.Errorf("reading the last dispatch of task %s: %w", f.TaskID, err)
	}

	if d.ID != f.DispatchID {
		return false, nil
	}

	if f.prEventsRead {
		states, err := q.PullRequestStatesOf(ctx, store.PullRequestStatesOfParams{
			TaskID: nullString(f.TaskID), DispatchID: nullString(f.DispatchID),
		})
		if err != nil {
			return false, fmt.Errorf("reading what task %s's pull request did: %w", f.TaskID, err)
		}

		if len(states) != f.prEvents {
			return false, nil
		}
	}

	settled, err := q.PullRequestEscalationOf(ctx, store.PullRequestEscalationOfParams{
		TaskID: nullString(f.TaskID), DispatchID: nullString(f.DispatchID), Url: f.URL,
	})
	if err != nil {
		return false, fmt.Errorf("reading what task %s's pull request did: %w", f.TaskID, err)
	}

	return settled == 0, nil
}

// What the author is asked to do about a conflict or a failed required check, by settling's follow-up and by the
// Task a red pull request without auto-merge gets (reviewrounds.go, issue #2370).
const (
	conflictFix = "Merge the base into your branch, resolve the conflict keeping the intent of both sides, and rerun " +
		"the checks the merge affects."
	failedFix = "Fix a failure your diff causes; a failure outside your diff gets one rerun and an issue, as your " +
		"rules say for a flake."
)

// settling decides, from what was read: the outcome, a short reason, and the follow-up's note when the author
// has work to do.
func settling(f FollowedRequest, st githost.RequestState) (PullRequestOutcome, string, string) {
	head := st.Head
	if head == "" {
		head = f.Head
	}

	again := " Push the fix, turn auto-merge on again at the new head as your merge steps say, and call `finish` " +
		"again, saying \"auto-merge on at <sha>\"."

	switch {
	case st.Status == githost.RequestMerged:
		return PullRequestMerged, "merged", ""
	case st.Status == githost.RequestClosed:
		return PullRequestClosed, "closed without a merge", ""
	case !st.AutoMerge:
		// Open without auto-merge: a review or the owner merges it, and its merge or close wakes the coordinator. A
		// conflict or a failed check gets its Task from the review round step (redWithoutAutoMerge, issue #2370).
		return PullRequestPending, "", ""
	case st.Conflict:
		return PullRequestConflict, "conflicts with its base at " + short(head),
			fmt.Sprintf("Your pull request %s conflicts with its base at %s, after you finished with auto-merge on, "+
				"so it cannot merge. %s%s", f.URL, short(head), conflictFix, again)
	case len(st.Failed) > 0:
		checks := strings.Join(st.Failed, ", ")

		return PullRequestFailed, "required checks failed at " + short(head) + ": " + checks,
			fmt.Sprintf("The required checks of your pull request %s failed at %s, after you finished with "+
				"auto-merge on: %s. %s%s If the rerun is green and nothing else changed, "+
				"auto-merge is still on: call `finish` again, saying \"auto-merge on at %s\".",
				f.URL, short(head), checks, failedFix, again, short(head))
	default:
		return PullRequestPending, "", ""
	}
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}

	return sha
}

// pullRequestWakeText is what a pull_request escalation asks of the coordinator.
func pullRequestWakeText(e store.Event, p map[string]any) string {
	str := func(k string) string { v, _ := p[k].(string); return v }

	at := fmt.Sprintf("Pull request %s of task %s (run %s)", str("pull_request"), e.TaskID.String, e.RunID.String)

	switch PullRequestOutcome(str("state")) {
	case PullRequestMerged:
		if mc, base := str("merge_commit"), str("base"); mc != "" && base != "" {
			return fmt.Sprintf("%s merged into %s at %s. If what comes next waits for the CI on %s, keep the Run "+
				"open: the control plane wakes you once that CI ends at this commit, or at a later one of %s that "+
				"contains it. Else finish the Run if nothing else is left: hypomnema runs show %s --json",
				at, base, short(mc), base, base, e.RunID.String)
		}

		return fmt.Sprintf("%s merged. Finish the Run if nothing else is left: hypomnema runs show %s --json",
			at, e.RunID.String)
	case PullRequestClosed:
		return fmt.Sprintf("%s was closed without a merge: hypomnema tasks show %s --json", at, e.TaskID.String)
	case PullRequestReopened:
		return fmt.Sprintf("%s was reopened: the control plane follows it again, and the Run stays open until it merges "+
			"or is closed: hypomnema tasks show %s --json", at, e.TaskID.String)
	case PullRequestUnfollowed:
		return fmt.Sprintf("%s is not followed: the control plane holds no token for its repository; its worker "+
			"waited for its checks. Read it with the host's CLI, then finish the Run "+
			"if nothing else is left: hypomnema tasks show %s --json", at, e.TaskID.String)
	case PullRequestPending, PullRequestConflict, PullRequestFailed, PullRequestGone:
	}

	if refused := str("follow_up_refused"); refused != "" {
		return fmt.Sprintf("%s %s. A follow-up to its worker was refused (%s): create a Task with "+
			"\"continues\": %q for it: hypomnema tasks show %s --json", at, str("reason"), refused, e.TaskID.String,
			e.TaskID.String)
	}

	return fmt.Sprintf("%s %s. The control plane sent its worker follow-up %s; its end wakes you. Keep the Run "+
		"open: hypomnema tasks show %s --json", at, str("reason"), str("follow_up"), e.TaskID.String)
}

// ReadPullRequest finds and reads a followed pull request at its host (githost.FindRequest); the control plane
// gives it the Connection's token. githost.ErrNoRequest says the branch has none open.
type ReadPullRequest func(ctx context.Context, f FollowedRequest) (githost.Request, githost.RequestState, error)

// FollowPullRequests reads each pull request to follow once and settles it (with found false, only the branches
// whose pull request was not found yet). With found, it then reads the pull requests of open Runs no other part of
// the pass reads (readRunPullRequests, issue #2101). A branch without one is noted, so its lookup window runs from its first
// lookup; a pull request found is kept. A read that fails leaves that pull request for the next pass; its error is
// returned with the others, joined, after every one was tried.
func (s *Service) FollowPullRequests(ctx context.Context, read ReadPullRequest, found bool) error {
	follow, err := s.PullRequestsToFollow(ctx, found)
	if err != nil {
		return err
	}

	// The minute's pass reads one pull request once, whichever of its parts asks, and what the store says of the
	// pull requests of ended Tasks and open Runs to read is taken before it reads anything (issues #2101, #2128).
	var (
		reads = map[string]lookupRead{}
		ended []endedPRDue
		held  []heldReview
		due   []lookupGroup
		inDue = map[string]bool{}
		now   = s.clock.Now().UnixMilli()
	)

	if found {
		if err := s.seedReportPullRequests(ctx, now, follow); err != nil {
			return err
		}

		read = rememberReads(read, reads, func() int64 { return s.clock.Now().UnixMilli() })

		if ended, err = s.endedTaskPullRequestsDue(ctx); err != nil {
			return err
		}

		if held, err = heldReviews(ctx, s.read()); err != nil {
			return err
		}

		if due, err = s.runPullRequestsDue(ctx, now); err != nil {
			return err
		}

		for _, g := range due {
			inDue[strings.ToLower(g.url)] = true
		}
	}

	var errs []error
	seen := map[string]bool{}

	for _, f := range follow {
		beforeStates, err := s.read().PullRequestStatesOf(ctx, store.PullRequestStatesOfParams{
			TaskID: nullString(f.TaskID), DispatchID: nullString(f.DispatchID),
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("reading what task %s's pull request did: %w", f.TaskID, err))

			continue
		}

		f.prEventsRead, f.prEvents = true, len(beforeStates)
		f.readAt = s.clock.Now().UnixMilli()
		r, st, err := read(ctx, f)

		switch {
		case f.summaryOnly && (errors.Is(err, ErrCannotFollow) || errors.Is(err, githost.ErrNoRequest) ||
			errors.Is(err, githost.ErrRequestGone)):
			// A pull request named only in a stored summary that cannot be read or does not exist is ignored rather
			// than settled as unfollowed or recorded as an empty lookup.
		case errors.Is(err, ErrCannotFollow) && f.Hint != nil:
			f.URL = requestURL(f.Kind, *f.Hint)
			outcome, err := s.settlePullRequest(ctx, f, PullRequestUnfollowed, "not followed: no token for its repository",
				"")
			if err != nil {
				errs = append(errs, err)
			} else if outcome != PullRequestGone {
				if err := s.notePullRequest(ctx, f, f.URL); err != nil {
					errs = append(errs, err)
				} else if key := strings.ToLower(f.URL); !inDue[key] {
					inDue[key] = true
					if err := s.noteRunPullRequestRead(ctx, now, f.URL, readCannot); err != nil {
						errs = append(errs, err)
					}
				}
			}
		case errors.Is(err, ErrCannotFollow), errors.Is(err, githost.ErrNoRequest):
			// Nothing to read: the lookup window runs from the first time, and the branch is dropped after it.
			if !f.lookedUp {
				errs = append(errs, s.notePullRequest(ctx, f, ""))
			}
		case err != nil:
			errs = append(errs, fmt.Errorf("reading the pull request of %s: %w", f.Branch, err))
		default:
			f.Request, f.URL = r, requestURL(f.Kind, r)
			if got, ok := reads[strings.ToLower(f.URL)]; ok && got.readAt > 0 {
				f.readAt = got.readAt
			}
			if st.Head != "" {
				f.Head = strings.ToLower(st.Head)
			}

			if f.summaryOnly {
				owned, err := s.taskOwnsSummaryRequest(ctx, f, st)
				if err != nil {
					errs = append(errs, err)

					continue
				}

				if !owned {
					s.noteSummaryRejected(f.DispatchID, f.URL)

					continue
				}
			}

			if !f.Found || f.Hint == nil || *f.Hint != r {
				if err := s.notePullRequest(ctx, f, f.URL); err != nil {
					errs = append(errs, err)

					continue
				}
			}

			if err := s.recordPullRequestState(ctx, f.RunID, f.TaskID, f.DispatchID, f.URL, st, false); err != nil {
				errs = append(errs, err)
			}

			if err := s.queueFollowedGitHubHead(ctx, f, st); err != nil {
				errs = append(errs, err)
			}

			outcome, err := s.SettlePullRequest(ctx, f, st)
			if err != nil {
				errs = append(errs, err)
			} else if found && outcome != PullRequestGone {
				seen[strings.ToLower(f.URL)] = true
			}

			// Open and fine: a narrow or broad Task's green head gets its reviewer Task (issue #1801), and a head
			// with a verdict the step after it (issue #2091).
			if err == nil && outcome == PullRequestPending {
				if _, err := s.startReview(ctx, f, st); err != nil {
					errs = append(errs, err)
				}

				if err := s.takeReviewRound(ctx, f, st); err != nil {
					errs = append(errs, err)
				}
			}
		}
	}

	if found {
		errs = append(errs, s.followReviewStallRequests(ctx, read, seen, held))
		if _, err := s.settleEndedTaskPullRequests(ctx, read, reads, ended); err != nil {
			errs = append(errs, err)
		}

		errs = append(errs, s.readRunPullRequests(ctx, read, reads, due, now))
	}

	return errors.Join(errs...)
}

// notePullRequest keeps what a lookup of f's branch found: url, or an empty one for none.
func (s *Service) notePullRequest(ctx context.Context, f FollowedRequest, url string) error {
	err := s.write(ctx, func(q *store.Queries, now int64) error {
		return notePullRequestLookup(ctx, q, now, f.DispatchID, url)
	})
	if err != nil {
		return fmt.Errorf("keeping the pull request of task %s: %w", f.TaskID, err)
	}

	return nil
}

// notePullRequestLookup keeps what a lookup of a Dispatch's pull request found: url, or an empty one for none.
func notePullRequestLookup(ctx context.Context, q *store.Queries, now int64, dispatchID, url string) error {
	if err := q.NotePullRequestLookup(ctx, store.NotePullRequestLookupParams{
		DispatchID: dispatchID, Url: url, Now: now,
	}); err != nil {
		return err
	}

	if url == "" {
		return nil
	}

	return q.ForgetEmptyPullRequestLookup(ctx, dispatchID)
}

func requestURL(kind githost.Kind, r githost.Request) string {
	adapter, ok := githost.For(kind)
	if !ok {
		return ""
	}

	return adapter.RequestURL(r.Repo, r.Number)
}

// SettleClosedPullRequest settles, without reading the host, the followed pull request a pull_request event of the
// GitHub App said merged or closed (issue #1262): the one found on a succeeded Task's branch, as the minute's pass
// would settle it on its next read. It says how many it settled; one not found yet is left to that pass.
func (s *Service) SettleClosedPullRequest(ctx context.Context, r githost.Request, st githost.RequestState,
) (int, error) {
	if st.Status != githost.RequestMerged && st.Status != githost.RequestClosed {
		return 0, nil
	}

	if err := s.notePullRequestStateChanged(ctx, r); err != nil {
		return 0, err
	}

	if st.Status == githost.RequestMerged {
		if kind, known := registeredKind(ctx, s.read())(r.Repo.Host); known {
			if err := s.closeMergedReviewStalls(ctx, requestURL(kind, r)); err != nil {
				return 0, err
			}
		}
	}

	follow, err := s.PullRequestsToFollow(ctx, true)
	if err != nil {
		return 0, err
	}

	settled := 0

	for _, f := range follow {
		if !f.Found || f.Hint == nil || f.Hint.Number != r.Number || !strings.EqualFold(f.Repo.Host, r.Repo.Host) ||
			!strings.EqualFold(f.Repo.Path, r.Repo.Path) {
			continue
		}

		f.Request, f.URL = *f.Hint, requestURL(f.Kind, *f.Hint)
		if st.Head != "" {
			f.Head = strings.ToLower(st.Head)
		}

		outcome, err := s.SettlePullRequest(ctx, f, st)
		if err != nil {
			return settled, err
		}

		if outcome != PullRequestGone {
			if recErr := s.recordPullRequestState(ctx, f.RunID, f.TaskID, f.DispatchID, f.URL, st, true); recErr != nil {
				return settled, recErr
			}

			settled++
		}
	}

	if kind, known := registeredKind(ctx, s.read())(r.Repo.Host); known {
		ended, err := s.settleEndedClosedPullRequest(ctx, requestURL(kind, r), st)
		if err != nil {
			return settled, err
		}

		settled += ended

		// The pull request found by any other Dispatch of an open Run, as the minute's pass would settle it on its
		// next read (issue #2101): a reopening then finds it settled closed and makes it open again, and a read made
		// meanwhile is stale.
		found, err := s.settleFoundClosedPullRequest(ctx, requestURL(kind, r), st)
		if err != nil {
			return settled, err
		}

		settled += found

		reviewed, err := s.settleReviewedPullRequest(ctx, requestURL(kind, r), st, nil)
		if err != nil {
			return settled, err
		}

		settled += reviewed
	}

	return settled, nil
}

// notePullRequestStateChanged keeps on the lookups of r that the App said it merged, closed or reopened, so a read
// of it that began before is stale, whether or not an escalation is written (issue #2101).
func (s *Service) notePullRequestStateChanged(ctx context.Context, r githost.Request) error {
	kind, known := registeredKind(ctx, s.read())(r.Repo.Host)
	if !known {
		return nil
	}

	url := requestURL(kind, r)

	err := s.write(ctx, func(q *store.Queries, _ int64) error {
		return q.NotePullRequestStateChanged(ctx, url)
	})
	if err != nil {
		return fmt.Errorf("noting what the App said of pull request %s: %w", url, err)
	}

	return nil
}

// endedTaskPullRequest is a pull request found for a Dispatch of a Task that ended other than succeeded (issue
// #1802). The Run still waits for its merge or close.
type endedTaskPullRequest struct {
	TaskID     string
	RunID      string
	DispatchID string
	URL        string
	Host       string
	Repo       string
}

// endedTaskPullRequests lists endedTaskPullRequest of the open Runs.
func (s *Service) endedTaskPullRequests(ctx context.Context) ([]endedTaskPullRequest, error) {
	rows, err := s.read().ListEndedTaskPullRequests(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the pull requests of ended tasks: %w", err)
	}

	out := make([]endedTaskPullRequest, 0, len(rows))

	for _, r := range rows {
		if r.RepoHost.String == "" || r.Repo.String == "" {
			continue
		}

		out = append(out, endedTaskPullRequest{
			TaskID: r.TaskID, RunID: r.RunID, DispatchID: r.DispatchID, URL: r.Url,
			Host: r.RepoHost.String, Repo: r.Repo.String,
		})
	}

	return out, nil
}

// endedPRRead holds the pull request event state observed before asking the host, so settleEndedTaskPullRequest
// can reject a stale poll result if an event (such as a close followed by a reopen) arrived meanwhile (issue #1843).
type endedPRRead struct {
	checked     bool
	latestState string
	eventCount  int
	// changesChecked: stateChanges is what PullRequestStateChanges said before the read, so a merged, closed or
	// reopened delivery of the App's that wrote no escalation (its Run waited for the owner) still makes the read
	// stale (issue #2101, review round 3 of PR #2103).
	changesChecked bool
	stateChanges   int64
}

// endedPRDue is one ended Task's pull request to read in a pass, paired with what the store said before the pass
// read anything so a cached read from an earlier part of the pass stays guarded against concurrent App deliveries
// (issues #1843, #2128).
type endedPRDue struct {
	row    endedTaskPullRequest
	kind   githost.Kind
	repo   githost.Repo
	hint   *githost.Request
	before endedPRRead
}

// endedTaskPullRequestsDue lists the unsettled pull requests of ended Dispatches and snapshots their store state
// before the pass reads anything.
func (s *Service) endedTaskPullRequestsDue(ctx context.Context) ([]endedPRDue, error) {
	rows, err := s.endedTaskPullRequests(ctx)
	if err != nil {
		return nil, err
	}

	kindOf := registeredKind(ctx, s.read())
	seen := map[string]bool{}

	var out []endedPRDue

	for _, row := range rows {
		key := row.RunID + "\x00" + strings.ToLower(row.URL)
		if seen[key] {
			continue
		}

		kind, known := kindOf(row.Host)
		if !known {
			continue
		}

		hint := requestOnHost(row.URL, githost.Repo{Host: row.Host, Path: row.Repo}, kindOf)
		if hint == nil {
			continue
		}

		repo := hint.Repo

		beforeLatest, err := s.read().PullRequestLatestState(ctx, store.PullRequestLatestStateParams{
			RunID: nullString(row.RunID), Url: row.URL,
		})
		if err != nil {
			return nil, fmt.Errorf("reading what run %s's pull request %s did: %w", row.RunID, row.URL, err)
		}

		seen[key] = true

		if beforeLatest == string(PullRequestMerged) || beforeLatest == string(PullRequestClosed) {
			continue
		}

		beforeStates, err := s.read().PullRequestStatesOf(ctx, store.PullRequestStatesOfParams{
			TaskID: nullString(row.TaskID), DispatchID: nullString(row.DispatchID),
		})
		if err != nil {
			return nil, fmt.Errorf("reading what task %s's pull request did: %w", row.TaskID, err)
		}

		changes, err := s.read().PullRequestStateChanges(ctx, row.URL)
		if err != nil {
			return nil, fmt.Errorf("reading what the App said of pull request %s: %w", row.URL, err)
		}

		out = append(out, endedPRDue{
			row: row, kind: kind, repo: repo, hint: hint,
			before: endedPRRead{
				checked: true, latestState: beforeLatest, eventCount: len(beforeStates),
				changesChecked: true, stateChanges: changes,
			},
		})
	}

	return out, nil
}

// settleEndedTaskPullRequests reads the pull requests of ended Dispatches once and settles the ones that merged or
// closed. The App's merged or closed delivery takes the other path, settleEndedClosedPullRequest, without a read.
func (s *Service) settleEndedTaskPullRequests(ctx context.Context, read ReadPullRequest, reads map[string]lookupRead,
	due []endedPRDue,
) (int, error) {
	var (
		settled int
		errs    []error
	)

	for _, item := range due {
		row := item.row
		readAt := s.clock.Now().UnixMilli()

		_, st, err := read(ctx, FollowedRequest{
			TaskID: row.TaskID, RunID: row.RunID, DispatchID: row.DispatchID, Kind: item.kind, Repo: item.repo,
			Hint: item.hint, Found: true, URL: row.URL, readAt: readAt,
		})

		if got, ok := reads[strings.ToLower(row.URL)]; ok && got.readAt > 0 {
			readAt = got.readAt
		}

		if errors.Is(err, ErrCannotFollow) || errors.Is(err, githost.ErrNoRequest) {
			// Not read here, as the followed pass says once: the Run stays open until readRunPullRequests marks it unreadable.
			continue
		}

		if errors.Is(err, errReadBefore) {
			// Its read failed in an earlier part of the pass, which said so (issue #2101).
			continue
		}

		if err != nil {
			errs = append(errs, fmt.Errorf("reading the pull request %s of an ended task: %w", row.URL, err))

			continue
		}

		stale, err := s.pullRequestChangedSince(ctx, row, item.before)
		if err != nil {
			errs = append(errs, err)

			continue
		}

		if stale {
			continue
		}

		if err := s.recordPullRequestState(ctx, row.RunID, row.TaskID, row.DispatchID, row.URL, st, false); err != nil {
			errs = append(errs, err)
		}

		if st.Status == githost.RequestOpen {
			f := FollowedRequest{
				TaskID: row.TaskID, RunID: row.RunID, DispatchID: row.DispatchID, Kind: item.kind, Repo: item.repo,
				Hint: item.hint, Found: true, URL: row.URL, Request: *item.hint, Head: strings.ToLower(st.Head),
				readAt: readAt, ended: true,
			}
			if err := s.takeReviewRound(ctx, f, st); err != nil {
				errs = append(errs, err)
			}
		}

		if st.Status != githost.RequestMerged && st.Status != githost.RequestClosed {
			continue
		}

		written, err := s.settleEndedTaskPullRequest(ctx, row, st, item.before)
		if err != nil {
			errs = append(errs, err)

			continue
		}

		if written {
			settled++
		}
	}

	return settled, errors.Join(errs...)
}

// settleEndedClosedPullRequest settles the pull requests of ended Dispatches that the App's merged or closed
// delivery names, without reading the host (issue #1802).
func (s *Service) settleEndedClosedPullRequest(ctx context.Context, url string, st githost.RequestState,
) (int, error) {
	if st.Status != githost.RequestMerged && st.Status != githost.RequestClosed {
		return 0, nil
	}

	rows, err := s.endedTaskPullRequests(ctx)
	if err != nil {
		return 0, err
	}

	var (
		settled int
		errs    []error
	)

	seen := map[string]bool{}

	for _, row := range rows {
		if !strings.EqualFold(row.URL, url) {
			continue
		}

		key := row.RunID + "\x00" + strings.ToLower(row.URL)
		if seen[key] {
			continue
		}

		written, err := s.settleEndedTaskPullRequest(ctx, row, st, endedPRRead{})
		if err != nil {
			errs = append(errs, err)

			continue
		}

		if written {
			seen[key] = true
			settled++
		}
	}

	return settled, errors.Join(errs...)
}

// settleEndedTaskPullRequest writes the merged or closed escalation of a pull request found for an ended Dispatch,
// on that Dispatch, so the Run stops waiting for it. It writes nothing while its Run ended, while the Dispatch no
// longer names that pull request, while the Run's last word about it is already merged or closed, or when a poll
// read became stale because a pull request event arrived meanwhile (issue #1843).
func (s *Service) settleEndedTaskPullRequest(ctx context.Context, row endedTaskPullRequest, st githost.RequestState,
	before endedPRRead,
) (bool, error) {
	written := false

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		task, err := q.GetTask(ctx, row.TaskID)
		if err != nil {
			return notFound(err, "task", row.TaskID)
		}

		run, err := q.GetRun(ctx, task.RunID)
		if err != nil {
			return notFound(err, "run", task.RunID)
		}

		if RunStatus(run.Status) != RunOpen {
			return nil
		}

		state, err := q.PullRequestLatestState(ctx, store.PullRequestLatestStateParams{
			RunID: nullString(run.ID), Url: row.URL,
		})
		if err != nil {
			return fmt.Errorf("reading what run %s's pull request %s did: %w", run.ID, row.URL, err)
		}

		if state == string(PullRequestMerged) || state == string(PullRequestClosed) {
			return nil
		}

		if before.checked {
			if state != before.latestState {
				return nil
			}

			states, err := q.PullRequestStatesOf(ctx, store.PullRequestStatesOfParams{
				TaskID: nullString(row.TaskID), DispatchID: nullString(row.DispatchID),
			})
			if err != nil {
				return fmt.Errorf("reading what task %s's pull request did: %w", row.TaskID, err)
			}

			if len(states) != before.eventCount {
				return nil
			}
		}

		if before.changesChecked {
			changes, err := q.PullRequestStateChanges(ctx, row.URL)
			if err != nil {
				return fmt.Errorf("reading what the App said of pull request %s: %w", row.URL, err)
			}

			if changes != before.stateChanges {
				return nil
			}
		}

		if _, err := q.PullRequestLookupAt(ctx, store.PullRequestLookupAtParams{
			DispatchID: row.DispatchID, Url: row.URL,
		}); errors.Is(err, sql.ErrNoRows) {
			return nil
		} else if err != nil {
			return fmt.Errorf("reading the pull request found for task %s: %w", row.TaskID, err)
		}

		state = string(PullRequestClosed)
		reason := "closed without a merge"

		payload := map[string]any{
			"kind": string(EscalationPullRequest), "pull_request": row.URL, "reason": reason,
		}

		if st.Status == githost.RequestMerged {
			state, reason = string(PullRequestMerged), "merged"
			payload["reason"] = reason

			if st.Base != "" && st.MergeCommit != "" {
				payload["base"], payload["merge_commit"] = st.Base, strings.ToLower(st.MergeCommit)
				if hint := requestOnHost(row.URL, githost.Repo{Host: row.Host, Path: row.Repo},
					registeredKind(ctx, q)); hint != nil && hint.Repo.Path != "" {
					payload["repo"] = hint.Repo.Path
				}
			}

			if err := s.inbox.CloseMergedReviewStallsTx(ctx, q, now, row.URL); err != nil {
				return err
			}
		}

		payload["state"] = state

		if st.Head != "" {
			payload["head"] = strings.ToLower(st.Head)
		}

		if err := emit(ctx, q, now, event{
			kind: EventEscalation, run: row.RunID, task: row.TaskID, dispatch: row.DispatchID, payload: payload,
		}); err != nil {
			return err
		}

		if err := recordPullRequestStateTx(ctx, q, now, row.RunID, row.TaskID, row.DispatchID, row.URL,
			requestStatusOf(st), "", "", strings.ToLower(st.Head)); err != nil {
			return err
		}

		written = true

		return nil
	})
	if err != nil {
		return false, fmt.Errorf("settling the pull request %s of an ended task: %w", row.URL, err)
	}

	return written, nil
}
