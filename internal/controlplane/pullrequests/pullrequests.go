package pullrequests

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/secretmask"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// FollowEvery is how often the pull requests found on the branches of succeeded Tasks are read:
// pstack's watch-pr polls every 60 s by default (skills/poteto-mode/scripts/watch-pr/cli.ts:110) (issue #1053).
// A branch without one yet is looked up every orchestration.LookUpEvery for a short window (issue #1168).
const FollowEvery = time.Minute

// RequestTimeout bounds one read or status post of a pull request, as identityTimeout bounds a read of a token's
// account.
const RequestTimeout = 10 * time.Second

// noteTimeout bounds one pass over a merge request's note and threads. The calls of a pass are bounded in githost
// (KeepReviewNote); a pass cut short is taken up by the next one.
const noteTimeout = 2 * time.Minute

// App is the optional GitHub App used for repositories it covers (githubapp.App).
type App interface {
	FindRequest(ctx context.Context, kind githost.Kind, repo githost.Repo, branch string, hint *githost.Request,
	) (githost.Request, githost.RequestState, bool, error)
	ReadMergedCI(ctx context.Context) error
	// PostReview posts a review's summary and line comments with the App's token (issue #2262).
	PostReview(ctx context.Context, c orchestration.ReviewComments) error
	// AutoMerge turns auto-merge on or off for a pull request no worker made with the App's token (issue #2510).
	AutoMerge(ctx context.Context, c orchestration.AutoMergeChange) (githost.AutoMergeResult, error)
}

// RepoClient returns the HTTP client and token to reach repo's host with: its Connection's token and route. A
// repository without a token returns orchestration.ErrCannotFollow.
type RepoClient func(ctx context.Context, repo githost.Repo) (*http.Client, string, error)

// Follower follows pull requests on the branches of succeeded Tasks, finishes settled Runs, and posts queued review
// statuses (issues #1053, #1168, #1279, #1802).
type Follower struct {
	svc        *orchestration.Service
	app        App
	repoClient RepoClient
	publicURL  string
	logger     *slog.Logger
}

// New returns a Follower wired to svc, the optional GitHub App, the repository client factory, the control plane's
// public URL, and logger.
func New(
	svc *orchestration.Service, app App, repoClient RepoClient, publicURL string, logger *slog.Logger,
) *Follower {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	return &Follower{
		svc:        svc,
		app:        app,
		repoClient: repoClient,
		publicURL:  publicURL,
		logger:     logger,
	}
}

// Follow follows, until ctx ends, the pull requests on the branches of succeeded Tasks
// (orchestration.FollowPullRequests): every lookUp the branches without one found yet are looked up, and every
// every interval all are read. A conflict or a failed required check with auto-merge armed is sent to the author as a
// follow-up, and a merge or a close wakes the coordinator (issues #1053, #1168). Every interval, after the reads, the
// queued review statuses are posted (orchestration.PostReviewStatuses, issue #1279), each linking its Task under
// publicURL.
func (f *Follower) Follow(ctx context.Context, lookUp, every time.Duration) {
	statuses := f.ReviewStatusHost()

	looking := time.NewTicker(lookUp)
	defer looking.Stop()

	tick := time.NewTicker(every)
	defer tick.Stop()

	// Once at startup, for the Runs left open while the control plane was down (issue #1802), then every minute.
	f.finishSettledRuns(ctx)

	for {
		found := false

		select {
		case <-ctx.Done():
			return
		case <-looking.C:
		case <-tick.C:
			found = true
		}

		if err := f.svc.FollowPullRequests(ctx, f.ReadPullRequest, found); err != nil && ctx.Err() == nil {
			f.logger.WarnContext(ctx, "following the pull requests of succeeded tasks",
				slog.String("event", "controlplane.pull_requests_failed"), slog.String("error", err.Error()))
		}

		// A merge this pass recorded may have had its CI on the base end already (issue #1780).
		if f.app != nil {
			if err := f.app.ReadMergedCI(ctx); err != nil && ctx.Err() == nil {
				f.logger.WarnContext(ctx, "reading the CI after merges",
					slog.String("event", "controlplane.merged_ci_failed"), slog.String("error", err.Error()))
			}
		}

		if !found {
			continue
		}

		f.finishSettledRuns(ctx)

		if err := f.svc.PostReviewStatuses(ctx, statuses); err != nil && ctx.Err() == nil {
			f.logger.WarnContext(ctx, "posting the review statuses of pull requests",
				slog.String("event", "controlplane.review_statuses_failed"), slog.String("error", err.Error()))
		}

		if err := f.svc.PostGitLabNotes(ctx, statuses); err != nil && ctx.Err() == nil {
			f.logger.WarnContext(ctx, "writing the review notes of merge requests",
				slog.String("event", "controlplane.review_notes_failed"), slog.String("error", err.Error()))
		}
	}
}

// FollowOutside reviews, until ctx ends, the merge requests no worker made of the GitLab repositories whose switch is on
// (orchestration.ReviewOutsideRequests, issue #2930), every interval. It is apart from Follow: a slow GitLab does not
// delay the workers' merge requests.
func (f *Follower) FollowOutside(ctx context.Context, every time.Duration) {
	host := f.OutsideHost()

	tick := time.NewTicker(every)
	defer tick.Stop()

	for {
		if err := f.svc.ReviewOutsideRequests(ctx, host); err != nil && ctx.Err() == nil {
			f.logger.WarnContext(ctx, "reviewing the merge requests no worker made",
				slog.String("event", "controlplane.outside_reviews_failed"), slog.String("error", err.Error()))
		}

		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// OutsideHost reads the merge requests of a GitLab repository with its Connection's token.
func (f *Follower) OutsideHost() orchestration.OutsideHost {
	return orchestration.OutsideHost{
		List: func(ctx context.Context, repo githost.Repo, page int) (out githost.RequestPage, err error) {
			err = f.asConnection(ctx, repo, listTimeout, func(ctx context.Context, client *http.Client, token string) error {
				out, err = githost.ListOpenRequests(ctx, client, repo, page, token)

				return err
			})

			return out, err
		},
		Read: func(ctx context.Context, r githost.Request) (out githost.OpenRequest, err error) {
			err = f.asConnection(ctx, r.Repo, listTimeout, func(ctx context.Context, client *http.Client, token string) error {
				out, err = githost.ReadOpenRequest(ctx, client, r, token)

				return err
			})

			return out, err
		},
		Diff: func(ctx context.Context, r githost.Request) (diff string, cut bool, err error) {
			err = f.asConnection(ctx, r.Repo, diffTimeout, func(ctx context.Context, client *http.Client, token string) error {
				diff, cut, err = githost.RequestDiff(ctx, client, r, token)

				return err
			})

			return diff, cut, err
		},
	}
}

// listTimeout bounds one call for the merge requests no worker made, as a page of 100 is slower than one of them.
const listTimeout = 30 * time.Second

// diffTimeout bounds the reading of a whole diff, a call for each 100 files.
const diffTimeout = 2 * time.Minute

// asConnection runs call, for at most limit, with the client and token of repo's Connection. Its error never holds the
// token; githost's say only the host's status, so what they wrap stays readable.
func (f *Follower) asConnection(ctx context.Context, repo githost.Repo, limit time.Duration,
	call func(ctx context.Context, client *http.Client, token string) error,
) error {
	client, token, err := f.repoClient(ctx, repo)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()

	return hideToken(call(ctx, client, token), token)
}

// finishSettledRuns finishes the open Runs whose Tasks and pull requests have ended (issue #1802).
func (f *Follower) finishSettledRuns(ctx context.Context) {
	done, err := f.svc.FinishSettledRuns(ctx, f.ReadPullRequest)
	if err != nil && ctx.Err() == nil {
		f.logger.WarnContext(ctx, "finishing the runs that have ended",
			slog.String("event", "controlplane.finish_runs_failed"), slog.String("error", err.Error()))
	}

	for _, id := range done {
		f.logger.InfoContext(ctx, "finished a run whose tasks and pull requests have ended",
			slog.String("event", "controlplane.run_finished_by_itself"), slog.String("run", id))
	}
}

// ReadPullRequest finds and reads a followed pull request with the token of its repository's Connection, the one
// its worker was given, by the Connection's route, as the account of a token is read (gitIdentities.lookup). A
// repository without a token is not read: orchestration.ErrCannotFollow, as its worker used the node's own login
// and was told to wait for the checks itself (node/runner's prompt).
func (f *Follower) ReadPullRequest(ctx context.Context, req orchestration.FollowedRequest,
) (githost.Request, githost.RequestState, error) {
	// A repository the owner's GitHub App covers is read with the App's token, which counts against the App's own
	// limit (issue #1262).
	var appErr error
	if f.app != nil {
		r, st, ok, err := f.app.FindRequest(ctx, req.Kind, req.Repo, req.Branch, req.Hint)
		if ok {
			return r, st, err
		}

		appErr = err
	}

	client, token, err := f.repoClient(ctx, req.Repo)
	if errors.Is(err, orchestration.ErrCannotFollow) && appErr != nil {
		// The App covers the repository but its token could not be made: a failure that says nothing of the pull
		// request, not a repository without a token (issue #2101).
		return githost.Request{}, githost.RequestState{}, appErr
	}

	if err != nil {
		return githost.Request{}, githost.RequestState{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()

	r, st, err := githost.FindRequest(ctx, client, req.Kind, req.Repo, req.Branch, req.Hint, token)
	if errors.Is(err, githost.ErrNoRequest) {
		return githost.Request{}, githost.RequestState{}, err
	}

	if err != nil {
		return githost.Request{}, githost.RequestState{}, hideToken(err, token)
	}

	// Only the GitHub App's deliveries say when the CI on the base ends after a merge (issue #1780): a repository it
	// does not cover keeps no merge commit, so its coordinator is not told to wait for a wake-up that never comes.
	st.Base, st.MergeCommit = "", ""

	return r, st, nil
}

// ReviewStatusHost reads pull requests and posts the review status with the token of each repository's
// Connection (issue #1279); a branch's pull request is found as ReadPullRequest finds it, with the GitHub App's
// token where the App covers the repository. The App asks only to read statuses (githubapp.Permissions), so the
// status is posted with the Connection's token; a repository without one gets none. A status links its Task on
// the control plane's Team page when publicURL is set. A review's comments go with the GitHub App's token, which
// writes pull requests; a repository it does not cover gets none (issue #2262). Auto-merge of a pull request no
// worker made goes with the App's token on GitHub and with the Connection's on GitLab (issue #2510).
func (f *Follower) ReviewStatusHost() orchestration.ReviewStatusHost {
	var review func(ctx context.Context, c orchestration.ReviewComments) error
	if f.app != nil {
		review = f.app.PostReview
	}

	return orchestration.ReviewStatusHost{
		Review:    review,
		AutoMerge: f.autoMerge,
		Note:      f.keepNote,
		Find:      f.ReadPullRequest,
		Read: func(ctx context.Context, kind githost.Kind, r githost.Request) (githost.RequestState, error) {
			client, token, err := f.repoClient(ctx, r.Repo)
			if err != nil {
				return githost.RequestState{}, err
			}

			ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
			defer cancel()

			st, err := githost.ReadRequest(ctx, client, kind, r, token)

			return st, hideToken(err, token)
		},
		Post: func(ctx context.Context, s orchestration.ReviewStatus) error {
			client, token, err := f.repoClient(ctx, s.Request.Repo)
			if err != nil {
				return err
			}

			target := ""
			if f.publicURL != "" && s.TaskID != "" {
				target = f.publicURL + "/team?" + url.Values{"task": {s.TaskID}}.Encode()
			}

			ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
			defer cancel()

			statusContext := githost.ReviewStatusContext
			if s.Kind == githost.GitLab {
				statusContext = "review"
			}

			return hideToken(githost.PostStatus(ctx, client, s.Kind, s.Request.Repo, s.Head, githost.Status{
				Context: statusContext, State: s.State, Description: s.Description,
				TargetURL: target,
			}, token), token)
		},
	}
}

// keepNote keeps a review's note and threads on its merge request, without the Connection's own token in any text.
func (f *Follower) keepNote(ctx context.Context, n githost.ReviewNote) error {
	client, token, err := f.repoClient(ctx, n.Request.Repo)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, noteTimeout)
	defer cancel()

	if token != "" {
		hide := func(text string) string { return strings.ReplaceAll(text, token, secretmask.Mask) }

		n.Open, n.Closed = slices.Clone(n.Open), slices.Clone(n.Closed)
		for i := range n.Open {
			n.Open[i].Body = hide(n.Open[i].Body)
		}

		for i := range n.Closed {
			n.Closed[i].Reply = hide(n.Closed[i].Reply)
		}

		text := n.Text
		n.Text = func(threads map[string]githost.ThreadNote) (string, error) {
			body, err := text(threads)

			return hide(body), err
		}
	}

	return hideToken(githost.KeepReviewNote(ctx, client, n, token), token)
}

// autoMerge turns auto-merge on or off: on GitHub with the App, which alone may (a repository it does not cover gets
// none), on GitLab with the repository's Connection.
func (f *Follower) autoMerge(ctx context.Context, c orchestration.AutoMergeChange) (githost.AutoMergeResult, error) {
	if c.Kind == githost.GitHub {
		if f.app == nil {
			return githost.AutoMergeResult{}, orchestration.ErrCannotFollow
		}

		return f.app.AutoMerge(ctx, c)
	}

	client, token, err := f.repoClient(ctx, c.Request.Repo)
	if err != nil {
		return githost.AutoMergeResult{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()

	if !c.On {
		return githost.AutoMergeResult{}, hideToken(githost.DisableAutoMerge(ctx, client, c.Kind, c.Request, token), token)
	}

	got, err := githost.EnableAutoMerge(ctx, client, c.Kind, c.Request, c.Head, c.Base, token)

	return got, hideToken(err, token)
}

// hideToken keeps the token out of an error: what a host or a proxy answers may repeat it, and errors reach the log.
func hideToken(err error, token string) error {
	if err == nil || token == "" || !strings.Contains(err.Error(), token) {
		return err
	}

	return errors.New(strings.ReplaceAll(err.Error(), token, "[token]"))
}
