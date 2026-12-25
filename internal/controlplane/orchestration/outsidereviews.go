package orchestration

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// The merge requests of a GitLab repository that no worker made are reviewed by themselves while the repository's
// switch (Repo.GitLabReviewComments) is on (issue #2930; docs/decisions/2026-12-24-review-outside-merge-requests-on-gitlab.md).
// The control plane lists the open ones every OutsideEvery and compares each one's head, draft and target with its row
// (outside_requests): a poller compares revisions, as Jenkins' branch sources and the Concourse merge request resource
// do. A review only comments: its result is bound to the merge request and head its row names (recordOutsideReview),
// and every reader of verdicts that acts on one leaves it out (ListReviewVerdicts).

// outsideGitLabCreatedBy is who the Run of such a review is created by, which no other Run may name (createRunOnce).
const outsideGitLabCreatedBy = "gitlab"

// OutsideEvery is how often the open merge requests of a repository are listed.
const OutsideEvery = 2 * time.Minute

const (
	// outsideQuiet is how long a head stands before it is reviewed, so that fixup pushes get one review.
	outsideQuiet = 10 * time.Minute
	// maxOutsideReviews is how many completed reviews a merge request gets, as CodeRabbit pauses after 5 reviewed
	// commits; here for good.
	maxOutsideReviews = 5
	// maxOutsideStarts is how many reviews of a repository start in outsideStartsWindow.
	maxOutsideStarts    = 5
	outsideStartsWindow = time.Hour
	// maxOutsideLive is how many run at once, over all repositories.
	maxOutsideLive = 2
	// outsideRefusedWait is when a repository whose token was refused is asked again.
	outsideRefusedWait = 10 * time.Minute
)

// OutsideHost reads the merge requests of a GitLab repository with its Connection's token; ErrCannotFollow for a
// repository without one.
type OutsideHost struct {
	List func(ctx context.Context, repo githost.Repo, page int) (githost.RequestPage, error)
	Read func(ctx context.Context, r githost.Request) (githost.OpenRequest, error)
	Diff func(ctx context.Context, r githost.Request) (diff string, cut bool, err error)
}

// outsideWaits are the times before which a repository is not asked again. They are in memory only: a quiet pass writes
// nothing, and a restart costs one refused call.
type outsideWaits struct {
	mu    sync.Mutex
	until map[string]time.Time
}

func outsideKey(host, path string) string { return strings.ToLower(host + "/" + path) }

func (w *outsideWaits) waiting(key string, now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()

	return now.Before(w.until[key])
}

func (w *outsideWaits) set(key string, until time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.until == nil {
		w.until = map[string]time.Time{}
	}

	w.until[key] = until
}

// outsideFailed keeps when repo is asked again after err: what the host asks for with a little added, so that the
// repositories of one host do not all come back at once, or outsideRefusedWait when it refused the token.
func (s *Service) outsideFailed(key string, err error) {
	now := s.clock.Now()

	var answer *githost.AnswerError

	switch {
	case errors.Is(err, ErrCannotFollow):
		s.outsideWaits.set(key, now.Add(outsideRefusedWait))
	case !errors.As(err, &answer):
	case (answer.Status == 429 || answer.Status == 403) && answer.Wait > 0:
		s.outsideWaits.set(key, now.Add(answer.Wait+time.Duration(s.random()*float64(OutsideEvery))))
	case answer.Status == 401 || answer.Status == 403 || answer.Status == 404:
		s.outsideWaits.set(key, now.Add(outsideRefusedWait))
	}
}

// ReviewOutsideRequests is one pass: the open merge requests of each repository whose switch is on are listed and
// compared with their rows, then the reviews that are due start, the oldest due first. A repository that fails holds no
// other; the errors are returned joined.
func (s *Service) ReviewOutsideRequests(ctx context.Context, host OutsideHost) error {
	repos, err := s.read().ListOutsideReviewRepos(ctx)
	if err != nil {
		return fmt.Errorf("listing the repositories whose merge requests are reviewed: %w", err)
	}

	var errs []error

	seen := map[string]githost.OpenRequest{}

	for _, repo := range repos {
		if s.outsideWaits.waiting(outsideKey(repo.Host, repo.Path), s.clock.Now()) {
			continue
		}

		listed, err := s.followOutsideRepo(ctx, host, repo)
		if err != nil {
			errs = append(errs, fmt.Errorf("following the merge requests of %s/%s: %w", repo.Host, repo.Path, err))
		}

		maps.Copy(seen, listed)
	}

	return errors.Join(append(errs, s.startDueOutsideReviews(ctx, host, seen))...)
}

// outsideListing is what one listing of a repository gave. asked and answered are our clock around the first page, and
// date the host's as it answered it.
type outsideListing struct {
	requests        map[string]githost.OpenRequest
	complete        bool
	date            time.Time
	asked, answered time.Time
}

func (s *Service) listOutside(ctx context.Context, host OutsideHost, repo githost.Repo) (outsideListing, error) {
	l := outsideListing{requests: map[string]githost.OpenRequest{}, asked: s.clock.Now()}

	for page := 1; page != 0; {
		got, err := host.List(ctx, repo, page)
		if err != nil {
			return l, err
		}

		if page == 1 {
			l.answered, l.date = s.clock.Now(), got.Date
		}

		fresh := false

		for _, r := range got.Requests {
			pr := requestURL(githost.GitLab, githost.Request{Repo: repo, Number: r.Number})
			if _, again := l.requests[pr]; !again {
				fresh = true
			}

			l.requests[pr] = r
		}

		// A host that ignores the page asked for would never end.
		if got.Next != 0 && (got.Next <= page || !fresh) {
			return l, fmt.Errorf("%s gave the same page of merge requests again", repo.Host)
		}

		page = got.Next
	}

	l.complete = true

	return l, nil
}

const outsideNoDate = "GitLab's answer has no usable Date, so what was opened before the switch cannot be told apart"

// followOutsideRepo lists repo's open merge requests and writes what changed, in one transaction and only for the
// activation repo was read with. It returns those listed, none when a call failed: no review starts on a pass that did
// not see everything.
func (s *Service) followOutsideRepo(ctx context.Context, host OutsideHost, repo store.OutsideReviewRepo,
) (map[string]githost.OpenRequest, error) {
	where := githost.Repo{Host: repo.Host, Path: repo.Path}

	listed, failure := s.listOutside(ctx, host, where)
	if failure != nil {
		s.outsideFailed(outsideKey(repo.Host, repo.Path), failure)
	}

	next := repo

	switch {
	case failure != nil:
		next.Error = cutLine(failure.Error(), 300)
	default:
		next.Error = ""
	}

	if !repo.Boundary.Valid {
		if listed.date.IsZero() {
			// Nothing is kept: without the activation in GitLab's time, a new one could become baseline for good.
			listed.requests, listed.complete = nil, false

			if failure == nil {
				next.Error = outsideNoDate
			}
		} else {
			// The start of the interval the switch was turned on in, by GitLab's clock: the one place of its answer's
			// Date that is surely not after it.
			since := listed.answered.Sub(time.UnixMilli(repo.ActivatedAt))
			next.Boundary = nullString(listed.date.Add(-since).UTC().Format(time.RFC3339Nano))
		}
	}

	if listed.complete && !repo.ListedAt.Valid {
		next.ListedAt = sql.NullInt64{Int64: s.clock.Now().UnixMilli(), Valid: true}
	}

	changes, err := s.outsideChanges(ctx, host, where, listed)
	if err != nil {
		failure = errors.Join(failure, err)
	}

	if failure != nil {
		listed.requests = nil // what was read of them is in changes
	}

	if next == repo && changes.none() {
		return listed.requests, failure
	}

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		active, err := q.OutsideReviewRepoActive(ctx, store.OutsideReviewRepoActiveParams{
			Host: repo.Host, Path: repo.Path, ActivatedAt: repo.ActivatedAt,
		})
		if err != nil || active == 0 {
			listed.requests = nil // switched off, or off and on again: this pass is not the new activation's

			return err
		}

		if next != repo {
			if next.Error != repo.Error {
				next.ErrorAt = sql.NullInt64{Int64: now, Valid: next.Error != ""}
			}

			if err := q.UpdateOutsideReviewRepo(ctx, store.UpdateOutsideReviewRepoParams{
				Boundary: next.Boundary, ListedAt: next.ListedAt, Error: next.Error, ErrorAt: next.ErrorAt,
				Host: repo.Host, Path: repo.Path,
			}); err != nil {
				return fmt.Errorf("keeping what the listing said: %w", err)
			}
		}

		return s.keepOutsideChanges(ctx, q, now, where, next.Boundary.String, changes)
	})
	if err != nil {
		return nil, errors.Join(failure, err)
	}

	return listed.requests, failure
}

// outsideChanges are the merge requests of a pass that something is written for, by URL: those new or changed, those
// that ended, and those a worker has taken while a review was due or running.
type outsideChanges struct {
	changed map[string]githost.OpenRequest
	ended   []string
	taken   map[string]githost.OpenRequest
}

func (c outsideChanges) none() bool { return len(c.changed)+len(c.ended)+len(c.taken) == 0 }

// outsideChanges compares listed with the open rows of repo. A row that a complete listing does not have is read by
// itself, and ended only when that says so: absence alone never means closed.
func (s *Service) outsideChanges(ctx context.Context, host OutsideHost, repo githost.Repo, listed outsideListing,
) (outsideChanges, error) {
	c := outsideChanges{changed: map[string]githost.OpenRequest{}, taken: map[string]githost.OpenRequest{}}
	q := s.read()

	rows, err := q.OpenOutsideRequests(ctx, store.OpenOutsideRequestsParams{Host: repo.Host, Path: repo.Path})
	if err != nil {
		return c, fmt.Errorf("reading the merge requests seen before: %w", err)
	}

	live, err := liveOutsideReviews(ctx, q)
	if err != nil {
		return c, err
	}

	open := make(map[string]store.OutsideRequest, len(rows))
	for _, row := range rows {
		open[strings.ToLower(row.PullRequest)] = row
	}

	now := s.clock.Now().UnixMilli()

	for pr, r := range listed.requests {
		row, known := open[strings.ToLower(pr)]

		switch {
		case r.Head == "": // no commit yet
		case !known || outsideMoved(row, r):
			c.changed[pr] = r
		case row.DueAt.Valid || live.of(pr):
			owner, err := outsideOwnerOf(ctx, q, now, repo, pr, r, row.FoundAt)
			if err != nil {
				return c, err
			}

			if owner == ownedByWorker || owner == ownedNow {
				c.taken[pr] = r
			}
		}

		delete(open, strings.ToLower(pr))
	}

	if !listed.complete {
		return c, nil
	}

	for _, row := range open {
		r, ok := gitLabRequest(ctx, q, row.PullRequest)
		if !ok {
			continue
		}

		now, err := host.Read(ctx, r)

		switch {
		case errors.Is(err, githost.ErrRequestGone), err == nil && now.Status != githost.RequestOpen:
			c.ended = append(c.ended, row.PullRequest)
		case err != nil:
			s.outsideFailed(outsideKey(repo.Host, repo.Path), err)

			return c, err
		}
	}

	return c, nil
}

func outsideMoved(row store.OutsideRequest, r githost.OpenRequest) bool {
	return row.Head != r.Head || (row.Draft == 1) != r.Draft || row.Target != r.Target
}

func (s *Service) keepOutsideChanges(ctx context.Context, q *store.Queries, now int64, repo githost.Repo,
	boundary string, c outsideChanges,
) error {
	base, err := outsideBase(ctx, q, repo)
	if err != nil {
		return err
	}

	since, err := time.Parse(time.RFC3339Nano, boundary)
	if len(c.changed) > 0 && err != nil {
		return fmt.Errorf("reading when the switch was turned on: %w", err)
	}

	for _, pr := range slices.Sorted(maps.Keys(c.changed)) {
		if err := s.keepOutsideRequest(ctx, q, now, repo, pr, c.changed[pr], base, since); err != nil {
			return err
		}
	}

	for _, pr := range slices.Sorted(maps.Keys(c.taken)) {
		if err := s.cancelOutsideReviews(ctx, q, now, pr); err != nil {
			return err
		}

		if err := q.ReleaseOutsideRequest(ctx, pr); err != nil {
			return fmt.Errorf("leaving %s to its worker: %w", pr, err)
		}
	}

	for _, pr := range c.ended {
		if err := s.cancelOutsideReviews(ctx, q, now, pr); err != nil {
			return err
		}

		row, err := q.OutsideRequestOf(ctx, pr)
		if err != nil {
			return notFound(err, "merge request", pr)
		}

		// What was due stays due, for when it is reopened.
		if err := q.EndOutsideRequest(ctx, store.EndOutsideRequestParams{
			Now: sql.NullInt64{Int64: now, Valid: true}, DueAt: row.DueAt, PullRequest: pr,
		}); err != nil {
			return fmt.Errorf("ending %s: %w", pr, err)
		}
	}

	return nil
}

// keepOutsideRequest keeps r as the row of pr and starts its quiet time when the change is one that is reviewed: a new
// head, leaving draft or coming onto the base branch; or, at first sight, when it was created since the switch.
func (s *Service) keepOutsideRequest(ctx context.Context, q *store.Queries, now int64, repo githost.Repo, pr string,
	r githost.OpenRequest, base string, since time.Time,
) error {
	row, err := q.OutsideRequestOf(ctx, pr)

	known := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("reading the row of %s: %w", pr, err)
	}

	reviewed := !r.Created.IsZero() && !r.Created.Before(since)
	if known {
		reviewed = outsideMoved(row, r) || row.DueAt.Valid
	}

	reviewed = reviewed && !r.Draft && r.Target == base && !r.Bot && row.Reviews < maxOutsideReviews

	if reviewed {
		found := now
		if known {
			found = row.FoundAt
		}

		owner, err := outsideOwnerOf(ctx, q, now, repo, pr, r, found)
		if err != nil {
			return err
		}

		reviewed = owner != ownedByWorker && owner != ownedNow
	}

	due := sql.NullInt64{Int64: now + outsideQuiet.Milliseconds(), Valid: reviewed}

	if !known {
		if err := q.InsertOutsideRequest(ctx, store.InsertOutsideRequestParams{
			PullRequest: pr, Host: repo.Host, Path: repo.Path, Head: r.Head, Draft: boolInt(r.Draft), Target: r.Target,
			Now: now, DueAt: due,
		}); err != nil {
			return fmt.Errorf("keeping %s: %w", pr, err)
		}

		return nil
	}

	assigned := row.TaskID

	if outsideMoved(row, r) {
		assigned = sql.NullString{}

		if err := s.cancelOutsideReviews(ctx, q, now, pr); err != nil {
			return err
		}
	}

	if err := q.ChangeOutsideRequest(ctx, store.ChangeOutsideRequestParams{
		Head: r.Head, Draft: boolInt(r.Draft), Target: r.Target, DueAt: due, TaskID: assigned, PullRequest: pr,
	}); err != nil {
		return fmt.Errorf("keeping the change of %s: %w", pr, err)
	}

	return nil
}

// outsideBase is the one branch whose merge requests are reviewed: the registered base, else DefaultBase, as a Run's.
func outsideBase(ctx context.Context, q *store.Queries, repo githost.Repo) (string, error) {
	base, err := q.BaseOfRepo(ctx, store.BaseOfRepoParams{Host: repo.Host, Path: repo.Path})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("reading the base branch of %s: %w", repo, err)
	}

	return or(base.String, DefaultBase), nil
}

// outsideOwner is whose a merge request is.
type outsideOwner int

const (
	// ownedByNobody: no worker made it, so it is reviewed here.
	ownedByNobody outsideOwner = iota
	// ownedByWorker: a worker made it, in a Run of any status.
	ownedByWorker
	// ownedNow: a Task of an open Run pushes to its branch.
	ownedNow
	// ownedPerhaps: a worker that has not said so yet may have made it.
	ownedPerhaps
)

// outsideOwnerOf says whose merge request pr is, first seen at foundAt. A branch says so only in the same project: a
// fork's owner names its branches as they like. The author is a hint, never proof: workers write as a Connection's
// account, and so may the owner by hand; it only makes a merge request wait while a worker may still say it is its own.
func outsideOwnerOf(ctx context.Context, q *store.Queries, now int64, repo githost.Repo, pr string,
	r githost.OpenRequest, foundAt int64,
) (outsideOwner, error) {
	if !r.Fork {
		if id, ok := strings.CutPrefix(r.Source, "hyp/"); ok {
			made, err := taskOfRepo(ctx, q, id, repo)
			if err != nil || made {
				return ownedByWorker, err
			}
		}

		pushing, err := q.TasksPushingToOfOpenRuns(ctx, store.TasksPushingToOfOpenRunsParams{
			RepoHost: repo.Host, Repo: repo.Path, Branch: r.Source,
		})
		if err != nil {
			return 0, fmt.Errorf("reading the tasks that push to %s: %w", r.Source, err)
		}

		if slices.ContainsFunc(pushing, func(t store.Task) bool { return !readOnlyProfile(t.Profile) }) {
			return ownedNow, nil
		}
	}

	found, err := q.WorkerTasksOfRequest(ctx, pr)
	if err != nil {
		return 0, fmt.Errorf("reading the tasks %s was found for: %w", pr, err)
	}

	// A Task that continued another's branch did not make the merge request it was found on.
	if slices.ContainsFunc(found, func(t store.Task) bool {
		return !t.PushBranch.Valid || t.PushBranch.String == TaskPushBranch(t.ID, "")
	}) {
		return ownedByWorker, nil
	}

	accounts, err := q.ListConnectionsOf(ctx, repo.Host)
	if err != nil {
		return 0, fmt.Errorf("reading the accounts of %s: %w", repo.Host, err)
	}

	if !slices.ContainsFunc(accounts, func(c store.Connection) bool {
		name := cmp.Or(c.GitName.String, c.Account.String)

		return name != "" && strings.EqualFold(name, r.Author)
	}) {
		return ownedByNobody, nil
	}

	running, err := q.WorkersThatMayPublish(ctx, store.WorkersThatMayPublishParams{
		Before: sql.NullInt64{Int64: foundAt, Valid: true}, Host: nullString(repo.Host), Path: nullString(repo.Path),
	})
	if err != nil {
		return 0, fmt.Errorf("reading the workers of %s: %w", repo, err)
	}

	if running > 0 {
		return ownedPerhaps, nil
	}

	tasks, err := q.SucceededWorkerTasksOfRepo(ctx, store.SucceededWorkerTasksOfRepoParams{
		Host: nullString(repo.Host), Path: nullString(repo.Path),
	})
	if err != nil {
		return 0, fmt.Errorf("reading the finished tasks of %s: %w", repo, err)
	}

	run := store.Run{Repo: nullString(repo.Path), RepoHost: nullString(repo.Host)}

	for _, t := range tasks {
		if pending, err := lookupPending(ctx, q, now, run, t); err != nil || pending {
			return ownedPerhaps, err
		}
	}

	return ownedByNobody, nil
}

// taskOfRepo reports whether id is a Task of a Run on repo.
func taskOfRepo(ctx context.Context, q *store.Queries, id string, repo githost.Repo) (bool, error) {
	t, err := q.GetTask(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("reading task %s: %w", id, err)
	}

	run, err := q.GetRun(ctx, t.RunID)
	if err != nil {
		return false, notFound(err, "run", t.RunID)
	}

	return strings.EqualFold(run.RepoHost.String, repo.Host) && strings.EqualFold(run.Repo.String, repo.Path), nil
}

// liveReviews are the reviews that have not ended, by merge request.
type liveReviews struct {
	tasks []store.Task
	by    map[string]bool
}

func (l liveReviews) of(pr string) bool { return l.by[strings.ToLower(pr)] }

func liveOutsideReviews(ctx context.Context, q *store.Queries) (liveReviews, error) {
	tasks, err := q.LiveOutsideReviews(ctx)
	if err != nil {
		return liveReviews{}, fmt.Errorf("reading the running reviews of outside merge requests: %w", err)
	}

	l := liveReviews{tasks: tasks, by: make(map[string]bool, len(tasks))}
	kindOf := registeredKind(ctx, q)

	for _, t := range tasks {
		l.by[strings.ToLower(specReviewTarget(t.Spec, kindOf))] = true
	}

	return l, nil
}

// cancelOutsideReviews asks the running reviews of pr to stop. A review no row names any more records nothing, also
// when its result still arrives.
func (s *Service) cancelOutsideReviews(ctx context.Context, q *store.Queries, now int64, pr string) error {
	live, err := q.LiveOutsideReviews(ctx)
	if err != nil {
		return fmt.Errorf("reading the running reviews of %s: %w", pr, err)
	}

	kindOf := registeredKind(ctx, q)

	for _, t := range live {
		if t.CancelRequestedAt.Valid || !strings.EqualFold(specReviewTarget(t.Spec, kindOf), pr) {
			continue
		}

		if err := s.cancelTask(ctx, q, now, t.ID, canceledByControlPlane(CancelReviewNotNeeded)); err != nil {
			return fmt.Errorf("canceling the review of %s: %w", pr, err)
		}
	}

	return nil
}

// syncOutsideReviews begins and ends activations as the repositories' switches are now, in the transaction that changed
// them: off and on again starts clean. Another base branch ends what is left of the reviews for the old one.
func (s *Service) syncOutsideReviews(ctx context.Context, q *store.Queries, now int64) error {
	on, err := q.SwitchedOnReviewRepos(ctx)
	if err != nil {
		return fmt.Errorf("reading the repositories whose merge requests are reviewed: %w", err)
	}

	wanted := map[string]githost.Repo{}

	for _, r := range on {
		if host, err := gitHostOf(ctx, q, r.Host); err == nil && host.Kind == githost.GitLab {
			wanted[outsideKey(r.Host, r.Path)] = githost.Repo{Host: r.Host, Path: r.Path}
		}
	}

	active, err := q.ListOutsideReviewRepos(ctx)
	if err != nil {
		return fmt.Errorf("reading the repositories whose merge requests are reviewed: %w", err)
	}

	for _, repo := range active {
		key := outsideKey(repo.Host, repo.Path)
		if _, still := wanted[key]; still {
			delete(wanted, key)

			if err := s.dropOutsideReviewsOffBase(ctx, q, now, repo); err != nil {
				return err
			}

			continue
		}

		rows, err := q.OutsideRequestsOfRepo(ctx, store.OutsideRequestsOfRepoParams{Host: repo.Host, Path: repo.Path})
		if err != nil {
			return fmt.Errorf("reading the reviews of %s: %w", repo.Path, err)
		}

		for _, row := range rows {
			if err := s.cancelOutsideReviews(ctx, q, now, row.PullRequest); err != nil {
				return err
			}
		}

		if err := q.DeleteOutsideReviewRepo(ctx, store.DeleteOutsideReviewRepoParams{
			Host: repo.Host, Path: repo.Path,
		}); err != nil {
			return fmt.Errorf("ending the reviews of %s: %w", repo.Path, err)
		}
	}

	for _, key := range slices.Sorted(maps.Keys(wanted)) {
		if err := q.InsertOutsideReviewRepo(ctx, store.InsertOutsideReviewRepoParams{
			Host: wanted[key].Host, Path: wanted[key].Path, Now: now,
		}); err != nil {
			return fmt.Errorf("starting the reviews of %s: %w", wanted[key], err)
		}
	}

	return nil
}

// dropOutsideReviewsOffBase cancels the running reviews of repo's merge requests into another branch than its base, and
// leaves those that wait, or whose note does, until their next change.
func (s *Service) dropOutsideReviewsOffBase(ctx context.Context, q *store.Queries, now int64,
	repo store.OutsideReviewRepo,
) error {
	base, err := outsideBase(ctx, q, githost.Repo{Host: repo.Host, Path: repo.Path})
	if err != nil {
		return err
	}

	rows, err := q.OutsideRequestsOffBase(ctx, store.OutsideRequestsOffBaseParams{
		Host: repo.Host, Path: repo.Path, Base: base,
	})
	if err != nil {
		return fmt.Errorf("reading the reviews of %s that are not into %s: %w", repo.Path, base, err)
	}

	for _, pr := range rows {
		if err := s.cancelOutsideReviews(ctx, q, now, pr); err != nil {
			return err
		}

		if err := q.ReleaseOutsideRequest(ctx, pr); err != nil {
			return fmt.Errorf("ending the review of %s: %w", pr, err)
		}
	}

	return nil
}

// OutsideReviews is where the automatic review of a repository's merge requests is, as the CLI and settings show it.
type OutsideReviews struct {
	// Initializing: nothing starts until the first complete listing.
	Initializing bool
	// WaitingQuiet are those whose last push is too recent, WaitingCapacity those that wait for a free place or for a
	// worker that may have made them, and Stopped those that had their last automatic review.
	WaitingQuiet, WaitingCapacity, Stopped int
	// Error is why the last listing failed, since ErrorAt.
	Error   string
	ErrorAt *time.Time
	// LastNote is the outcome of the newest review's note, "waiting" until it has one, "" when there is none.
	LastNote      string
	LastNoteAt    *time.Time
	LastNoteError string
}

// outsideReviewsOf is where the automatic review of each repository is, by outsideKey.
func (s *Service) outsideReviewsOf(ctx context.Context, q *store.Queries) (map[string]*OutsideReviews, error) {
	repos, err := q.ListOutsideReviewRepos(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the repositories whose merge requests are reviewed: %w", err)
	}

	out := make(map[string]*OutsideReviews, len(repos))

	for _, r := range repos {
		n, err := q.CountOutsideRequests(ctx, store.CountOutsideRequestsParams{
			Now: sql.NullInt64{Int64: s.clock.Now().UnixMilli(), Valid: true}, Most: maxOutsideReviews,
			Host: r.Host, Path: r.Path,
		})
		if err != nil {
			return nil, fmt.Errorf("counting the merge requests of %s: %w", r.Path, err)
		}

		state := &OutsideReviews{
			Initializing: !r.ListedAt.Valid, WaitingQuiet: int(n.WaitingQuiet),
			WaitingCapacity: int(n.WaitingCapacity), Stopped: int(n.Stopped),
			Error: r.Error, ErrorAt: optionalTime(r.ErrorAt),
		}

		note, err := q.LatestOutsideReviewNote(ctx, store.LatestOutsideReviewNoteParams{Host: r.Host, Path: r.Path})

		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return nil, fmt.Errorf("reading the last note of %s: %w", r.Path, err)
		default:
			at := millis(cmp.Or(note.DoneAt.Int64, note.QueuedAt))
			state.LastNote, state.LastNoteAt = or(note.Outcome.String, "waiting"), &at
			state.LastNoteError = note.Error
		}

		out[outsideKey(r.Host, r.Path)] = state
	}

	return out, nil
}
