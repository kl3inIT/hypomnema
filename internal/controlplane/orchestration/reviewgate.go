package orchestration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// ReviewContext is the pull request context read from GitHub at the head for a fork's review (issue #2477, row 4):
// the body, linked issues, conversation and review comments, check runs with their conclusions, and mergeable state.
type ReviewContext struct {
	Body           string
	LinkedIssues   []ReviewLinkedIssue
	Comments       []ReviewComment
	ReviewComments []ReviewComment
	Checks         []ReviewCheck
	Mergeable      string
}

// ReviewLinkedIssue is an issue linked to a pull request (e.g. closingIssuesReferences).
type ReviewLinkedIssue struct {
	Number int
	Title  string
	Body   string
}

// ReviewComment is a conversation comment or an inline review comment on a pull request.
type ReviewComment struct {
	Author string
	Path   string
	Line   int
	Body   string
}

// ReviewCheck is a check run or status context on a pull request's head commit.
type ReviewCheck struct {
	Name       string
	Status     string
	Conclusion string
}

// ReviewHead is an open pull request's head as a signed pull_request delivery names it.
type ReviewHead struct {
	Branch string
	SHA    string
	// Base is the branch it merges into, Title its title, Body its description.
	Base  string
	Title string
	Body  string
	// Draft says the pull request is still a draft: no review or pending status starts until ready (issue #2830).
	Draft bool
	// Fork says its head is in another repository than its base (issues #2262, #2477).
	Fork bool
	// Private says the target repository is private, read from the delivery's repository.private (issue #2477, row 6):
	// a fork's review on a private repository gets the full tools; on a public repository it gets the deny list.
	Private bool
	// HeadRepo is the repository its head is in, owner/name: the fork's for a fork, "" when the fork is gone.
	HeadRepo string
	// Diff reads the pull request's diff, for a fork's review.
	Diff func(ctx context.Context) (string, error)
	// Context reads the pull request's context at the head (body, linked issues, comments, review comments, checks,
	// mergeable state) for a fork's review (issue #2477, row 4).
	Context func(ctx context.Context) (ReviewContext, error)
	// Current reads the pull request's head now. GitHub may deliver an older head's event after a newer one's
	// (docs.github.com, "Webhooks deliveries are out of order"): the older head's review must not replace the newer's.
	Current func(ctx context.Context) (string, error)
}

// workRepo is the repository a worker's Task would have pushed the head to: the head's own. A fork's branch may
// bear a worker's branch name, as hyp/tsk_… forks do, and is still not the worker's.
func (h ReviewHead) workRepo(r githost.Request) string {
	if h.Fork {
		return h.HeadRepo
	}

	return r.Repo.Path
}

// ObserveGitHubReviewHead queues the merge status of an open head named by a signed pull_request delivery.
// A Task can own the branch before its Dispatch finishes. An exemption for a quick Task requires its push
// record, as in the follower. A head with no worker association is reviewed too (issue #2262): it gets a reviewer
// Task in a Run of its own and waits pending for its verdict, as ClawSweeper reviews every pull request on open and
// on each push (openclaw/openclaw .github/workflows/clawsweeper-dispatch.yml).
func (s *Service) ObserveGitHubReviewHead(ctx context.Context, r githost.Request, h ReviewHead) error {
	head, pr := strings.ToLower(h.SHA), requestURL(githost.GitHub, r)
	if r.Repo.Host != githost.GitHubHost || r.Repo.Path == "" || r.Number <= 0 || h.Branch == "" ||
		h.Draft || !fullSHA.MatchString(head) {
		return nil
	}

	// A repository whose review status is off gets no review of a head no worker made either: its status and
	// comments are posted together (postReviewStatus), and neither goes there (issue #2265).
	if enabled, err := reviewStatusEnabled(ctx, s.read(), githost.GitHub, r.Repo); err != nil || !enabled {
		return err
	}

	outside, err := s.outsideReviewOf(ctx, r, pr, head, h)
	if err != nil {
		return err
	}

	if outside != nil && outside.stale {
		return nil // the delivery of the current head reviews it
	}

	queue := func(outside *outsideReview) error {
		return s.write(ctx, func(q *store.Queries, now int64) error {
			enabled, err := reviewStatusEnabled(ctx, q, githost.GitHub, r.Repo)
			if err != nil || !enabled {
				return err
			}

			taskID, quick, err := reviewTaskOfGitHubHead(ctx, q, h.workRepo(r), h.Branch, head)
			if err != nil {
				return err
			}
			if err := q.RequeueMovedReviewStatus(ctx, store.RequeueMovedReviewStatusParams{
				PullRequest: pr, HeadSha: head, Now: now,
			}); err != nil {
				return err
			}

			switch {
			case taskID == "" && outside != nil:
				if err := s.startOutsideReview(ctx, q, now, r, pr, head, h, outside); err != nil {
					if errors.Is(err, errNewerReview) {
						return err
					}

					return refusedReviewError{err}
				}

				return nil
			case taskID == "":
				// Waits pending: nothing reviews it, and it never passes unreviewed.
				return q.QueueUnreviewedStatus(ctx, store.QueueUnreviewedStatusParams{
					PullRequest: pr, HeadSha: head, Now: now,
				})
			case quick:
				return q.QueueNoReviewStatus(ctx, store.QueueNoReviewStatusParams{
					PullRequest: pr, HeadSha: head, TaskID: nullString(taskID), Now: now,
				})
			default:
				return q.QueuePendingReviewStatus(ctx, store.QueuePendingReviewStatusParams{
					PullRequest: pr, HeadSha: head, TaskID: nullString(taskID), Now: now,
				})
			}
		})
	}

	err = queue(outside)

	// A review of another head was started since this delivery read the head: read it again, and supersede that
	// review only if this head is still the pull request's. A failed reread fails closed and supersedes nothing.
	for range maxHeadRechecks {
		if !errors.Is(err, errNewerReview) {
			break
		}

		confirmed, checkErr := s.checkHead(ctx, pr, head, h, outside)
		if checkErr != nil {
			err = checkErr

			break
		}

		if outside.stale {
			return nil // the delivery of the current head reviews it
		}

		if !confirmed {
			break
		}

		err = queue(outside)
	}

	var refused refusedReviewError
	switch {
	case errors.As(err, &refused):
		// Nothing of the review was kept; the head still waits pending (its repository is not registered, say).
		if err = queue(nil); err == nil {
			err = refused.err
		}
	case errors.Is(err, errNewerReview):
		// The head could not be confirmed against a live review of another head: queue its pending status
		// without superseding anything (issue #2419).
		if qErr := queue(nil); qErr != nil {
			err = qErr
		}
	}

	if err != nil {
		return fmt.Errorf("queueing the review of %s at %s: %w", pr, short(head), err)
	}

	return nil
}

// maxHeadRechecks bounds how often a delivery reads its pull request's head again while other heads' reviews keep
// being started (errNewerReview).
const maxHeadRechecks = 3

// refusedReviewError is a review of a pull request no worker made that could not be created: its transaction is undone.
type refusedReviewError struct{ err error }

func (r refusedReviewError) Error() string { return r.err.Error() }

func (r refusedReviewError) Unwrap() error { return r.err }

func reviewTaskOfGitHubHead(ctx context.Context, q *store.Queries, repo, branch, head string) (string, bool, error) {
	if repo == "" {
		return "", false, nil // a fork that is gone: no worker's
	}

	pusher, err := q.ReviewTaskOfPublishedHead(ctx, store.ReviewTaskOfPublishedHeadParams{
		Repo: repo, Branch: branch, Sha: head,
	})
	switch {
	case err == nil:
		quick := pusher.Branch == branch && pusher.Kind == "quick" && !reviewerProfile(pusher.Profile)
		if quick {
			// A quick Task waives nothing it continues: work an earlier Task pushed to the branch needs its review.
			reviewable, err := branchHasReviewableWork(ctx, q, branch)
			if err != nil {
				return "", false, err
			}

			quick = !reviewable
		}

		return pusher.ID, quick, nil
	case !errors.Is(err, sql.ErrNoRows):
		return "", false, err
	}

	id, err := q.ReviewTaskOfBranch(ctx, store.ReviewTaskOfBranchParams{
		Repo: repo, Branch: branch, DefaultTask: defaultTaskOf(branch),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}

	return id, false, err
}

// defaultTaskOf is the id of the Task whose own branch this is by its name (TaskPushBranch), or "".
func defaultTaskOf(branch string) string {
	id, own := strings.CutPrefix(branch, "hyp/")
	if !own {
		return ""
	}

	return id
}

// branchHasReviewableWork reports whether branch has, or after a node's silence may have, work that needs a review.
func branchHasReviewableWork(ctx context.Context, q *store.Queries, branch string) (bool, error) {
	return q.BranchHasReviewableWork(ctx, store.BranchHasReviewableWorkParams{
		Branch: branch, DefaultTask: defaultTaskOf(branch), NodeSilent: summaryNodeSilent,
		HandedOver: summarySilentHandover, SilentCancel: summarySilentCancel,
	})
}

// queueFollowedGitHubHead covers worker PRs whose webhook was missed or arrived before publish_branch finished.
func (s *Service) queueFollowedGitHubHead(ctx context.Context, f FollowedRequest, st githost.RequestState) error {
	if f.Kind != githost.GitHub || st.Status != githost.RequestOpen || st.Draft || !fullSHA.MatchString(f.Head) {
		return nil
	}

	enabled, err := reviewStatusEnabled(ctx, s.read(), f.Kind, f.Repo)
	if err != nil {
		return err
	}

	if !enabled {
		return nil
	}

	row, err := s.read().ReviewStatusOfHead(ctx, store.ReviewStatusOfHeadParams{
		PullRequest: f.URL, HeadSha: f.Head,
	})
	switch {
	case err == nil && row.Reason != "unreviewed" && row.Outcome.String != statusMoved &&
		row.Outcome.String != statusClosed:
		return nil
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("reading the review status of %s: %w", f.URL, err)
	}

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		if err := q.RequeueMovedReviewStatus(ctx, store.RequeueMovedReviewStatusParams{
			PullRequest: f.URL, HeadSha: f.Head, Now: now,
		}); err != nil {
			return err
		}

		return q.QueuePendingReviewStatus(ctx, store.QueuePendingReviewStatusParams{
			PullRequest: f.URL, HeadSha: f.Head, TaskID: nullString(f.TaskID), Now: now,
		})
	})
	if err != nil {
		return fmt.Errorf("queueing the review status of %s: %w", f.URL, err)
	}

	return nil
}
