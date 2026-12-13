package orchestration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// A Run whose review stall is about a pull request none of its Tasks' Dispatches found (issue #2685): the GitHub
// App's review of a pull request no worker made (startOutsideReview), or a coordinator's review of one. Nothing wrote
// that pull request's merge or close on the Run, since only a Dispatch's lookup is followed (pull_request_lookups),
// so reviewHoldsRun found no end and held it for good. What the pull request did is written on the Run's reviewer
// Task as it is for an author's: from the App's delivery (SettleClosedPullRequest, ReopenPullRequest) and from the
// minute's pass (followReviewStallRequests), which also reaches the Runs held before this change on its first pass.

// heldReview is an open Run whose last Task event holds a review stall on url, a pull request none of the Run's
// Dispatches found.
type heldReview struct {
	run, task, url string
}

// heldReviews lists the heldReview of the open Runs.
func heldReviews(ctx context.Context, q *store.Queries) ([]heldReview, error) {
	ids, err := q.ListOpenRunIDs(ctx)
	if err != nil || len(ids) == 0 {
		return nil, err
	}

	rows, err := q.ListLatestTaskEventsOfOpenRuns(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("reading the last task events of the open runs: %w", err)
	}

	var out []heldReview

	for _, row := range rows {
		stall, err := reviewStallFromPayload(row.Payload)
		if err != nil {
			return nil, err
		}

		if stall == nil || stall.PullRequest == "" || stall.TaskID == "" ||
			(!stall.WaitingForOwner && stall.Verdict != "incorrect") {
			continue
		}

		run, err := q.GetRun(ctx, row.RunID)
		if err != nil {
			return nil, notFound(err, "run", row.RunID)
		}

		own, err := runRequestURLs(ctx, q, run)
		if err != nil {
			return nil, err
		}

		if containsFold(own, stall.PullRequest) {
			continue // its Dispatch's lookup settles it
		}

		out = append(out, heldReview{run: row.RunID, task: stall.TaskID, url: stall.PullRequest})
	}

	return out, nil
}

func containsFold(list []string, s string) bool {
	return slices.ContainsFunc(list, func(v string) bool { return strings.EqualFold(v, s) })
}

// heldReviewRequests lists the pull requests the open Runs' heldReview are about.
func (s *Service) heldReviewRequests(ctx context.Context) ([]string, error) {
	held, err := heldReviews(ctx, s.read())
	if err != nil {
		return nil, err
	}

	urls := make([]string, 0, len(held))
	for _, h := range held {
		if !containsFold(urls, h.url) {
			urls = append(urls, h.url)
		}
	}

	return urls, nil
}

// settleReviewedPullRequest writes on each heldReview of url a pull_request escalation of what it did: merged or
// closed when the Run has not said so yet, reopened when the Run's last word is closed and it is open again. It says
// how many it wrote. The escalation names no merge commit: a review waits for no CI on the base (MergedCIWaits).
func (s *Service) settleReviewedPullRequest(ctx context.Context, url string, st githost.RequestState) (int, error) {
	state, reason := string(PullRequestClosed), "closed without a merge"

	switch st.Status {
	case githost.RequestMerged:
		state, reason = string(PullRequestMerged), "merged"
	case githost.RequestClosed:
	case githost.RequestOpen:
		state, reason = string(PullRequestReopened), "reopened"
	default:
		return 0, nil
	}

	written := 0

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		held, err := heldReviews(ctx, q)
		if err != nil {
			return err
		}

		for _, h := range held {
			if !strings.EqualFold(h.url, url) {
				continue
			}

			latest, err := q.PullRequestLatestState(ctx, store.PullRequestLatestStateParams{
				RunID: nullString(h.run), Url: h.url,
			})
			if err != nil {
				return fmt.Errorf("reading what run %s's reviewed pull request did: %w", h.run, err)
			}

			ended := latest == string(PullRequestMerged) || latest == string(PullRequestClosed)

			switch {
			case state == string(PullRequestReopened) && latest != string(PullRequestClosed):
				continue
			case state != string(PullRequestReopened) && ended:
				continue
			}

			dispatch := ""

			switch d, err := q.LastDispatchOfTask(ctx, h.task); {
			case err == nil:
				dispatch = d.ID
			case !errors.Is(err, sql.ErrNoRows):
				return fmt.Errorf("reading the last dispatch of task %s: %w", h.task, err)
			}

			payload := map[string]any{
				"kind": string(EscalationPullRequest), "state": state, "pull_request": h.url, "reason": reason,
			}
			if st.Head != "" {
				payload["head"] = strings.ToLower(st.Head)
			}

			if err := emit(ctx, q, now, event{
				kind: EventEscalation, run: h.run, task: h.task, dispatch: dispatch, payload: payload,
			}); err != nil {
				return err
			}

			written++
		}

		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("settling the reviewed pull request %s: %w", url, err)
	}

	return written, nil
}
