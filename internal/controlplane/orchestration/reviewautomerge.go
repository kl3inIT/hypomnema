package orchestration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// A pull request no worker made, reviewed correct at its current head, is merged by its host once its required checks
// pass, when its repository's switch says so (issue #2510; owner, 2026-12-09). The control plane turns the host's
// auto-merge on for that head, never the reviewer, whose fork review holds no token that writes (#2477), and it never
// merges directly: Kodiak and bors merge only a head whose checks passed, and the worker's own auto-merge rule waits
// for required checks (#714, githost.AutoMerge). It does so only when the repository requires checks and the pull
// request is not a draft (Kodiak's "missing branch protection" and "pull request is in draft state",
// bot/kodiak/evaluation.py), and says in the review's summary what it did or why not. Any other review status of the
// pull request (a new head pending its review, a verdict other than correct) turns auto-merge off, as bors cancels a
// pull request's batch on a push (lib/web/controllers/webhook_controller.ex, "synchronize"); GitHub drops it on a
// push only from someone without write access. Once on, the reviewer Task's Dispatch is noted as having found the pull
// request, so its Run is held open and told when it merges or closes, as a worker's pull request is (#1053, #2101).

// AutoMergeChange is a host's auto-merge to turn on, pinned to Head, or off, for a pull request no worker made.
type AutoMergeChange struct {
	Kind    githost.Kind
	Request githost.Request
	Head    string
	// Base is the branch it merges into, whose required checks are read.
	Base string
	On   bool
}

// mergeOutsideEnabled reports whether repo's switch turns auto-merge on for a pull request no worker made reviewed
// correct; an unregistered repository's is off.
func mergeOutsideEnabled(ctx context.Context, q *store.Queries, repo githost.Repo) (bool, error) {
	on, err := q.MergeOutsideOfRepo(ctx, store.MergeOutsideOfRepoParams{Host: repo.Host, Path: repo.Path})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("reading the auto-merge setting of %s/%s: %w", repo.Host, repo.Path, err)
	}

	return on != 0, nil
}

// outsideAutoMerge turns auto-merge on or off for row's open pull request st, read at row's head, and says what the
// review's summary says of it: "" when nothing is said.
func (s *Service) outsideAutoMerge(ctx context.Context, q *store.Queries, host ReviewStatusHost, kind githost.Kind,
	request githost.Request, row store.ReviewStatus, st githost.RequestState, task store.Task,
) (string, error) {
	if host.AutoMerge == nil {
		return "", nil
	}

	on, err := mergeOutsideEnabled(ctx, q, request.Repo)
	if err != nil || !on {
		return "", err
	}

	outside, err := outsideStatus(ctx, q, row, task)
	if err != nil || !outside {
		return "", err
	}

	change := AutoMergeChange{Kind: kind, Request: request, Head: row.HeadSha, Base: st.Base}

	if row.Reason != "correct" {
		if !st.AutoMerge {
			return "", nil
		}

		if _, err := host.AutoMerge(ctx, change); err != nil && !errors.Is(err, ErrCannotFollow) {
			return "", fmt.Errorf("turning auto-merge off on %s: %w", row.PullRequest, err)
		}

		return "", nil
	}

	if st.Draft {
		return "Auto-merge was not turned on: the pull request is a draft.", nil
	}

	if !st.AutoMerge {
		change.On = true

		got, err := host.AutoMerge(ctx, change)

		switch {
		case errors.Is(err, ErrCannotFollow):
			return "", nil
		case err != nil:
			return "", fmt.Errorf("turning auto-merge on on %s: %w", row.PullRequest, err)
		case !got.On:
			return "Auto-merge was not turned on: " + got.Reason + ".", nil
		}
	}

	d, err := q.LastDispatchOfTask(ctx, task.ID)
	if err != nil {
		return "", fmt.Errorf("reading the last dispatch of review task %s: %w", task.ID, err)
	}

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		return q.NotePullRequestLookup(ctx, store.NotePullRequestLookupParams{
			DispatchID: d.ID, Url: row.PullRequest, Now: now,
		})
	})
	if err != nil {
		return "", fmt.Errorf("noting the pull request of review task %s: %w", task.ID, err)
	}

	return "Auto-merge on at `" + row.HeadSha + "`: the host merges it once its required checks pass.", nil
}

// outsideStatus reports whether row is the review status of a pull request no worker made: one no reviewer Task
// could be made for, or one whose reviewer Task the control plane started for it (startOutsideReview).
func outsideStatus(ctx context.Context, q *store.Queries, row store.ReviewStatus, task store.Task) (bool, error) {
	if !row.TaskID.Valid {
		return row.Reason == "unreviewed", nil
	}

	if !reviewerProfile(task.Profile) {
		return false, nil
	}

	run, err := q.GetRun(ctx, task.RunID)
	if err != nil {
		return false, notFound(err, "run", task.RunID)
	}

	return run.CreatedBy == outsideCreatedBy, nil
}
