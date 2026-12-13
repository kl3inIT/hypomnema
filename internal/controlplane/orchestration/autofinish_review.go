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
// A pass's read is written only while the Run's pull request states are what they were before the pass read anything,
// as the ended Tasks' reads are guarded (settleEndedTaskPullRequest, issue #1843). A close can be undone with no
// delivery the control plane sees (it was down), so a Run held on a closed pull request is finished only after the
// host still says closed (confirmClosedReviews), as Orca rechecks before each removal (see autofinish.go).

// heldReview is an open Run whose last Task event holds a review stall on url, a pull request none of the Run's
// Dispatches found; latest and ends are what the Run said of url when it was listed: its last merged, closed or
// reopened, and how many of those it wrote.
type heldReview struct {
	run, task, url string
	latest         string
	ends           int64
}

// heldKey keys a heldReview by its Run and pull request.
func heldKey(run, url string) string { return run + "\x00" + strings.ToLower(url) }

// heldReviews lists the heldReview of the open Runs.
func heldReviews(ctx context.Context, q *store.Queries) ([]heldReview, error) {
	ids, err := q.ListOpenRunIDs(ctx)
	if err != nil || len(ids) == 0 {
		return nil, err
	}

	return heldReviewsOf(ctx, q, ids)
}

// heldReviewsOf lists the heldReview of those of ids that are open.
func heldReviewsOf(ctx context.Context, q *store.Queries, ids []string) ([]heldReview, error) {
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

		params := store.PullRequestLatestStateParams{RunID: nullString(row.RunID), Url: stall.PullRequest}

		latest, err := q.PullRequestLatestState(ctx, params)
		if err != nil {
			return nil, fmt.Errorf("reading what run %s's reviewed pull request did: %w", row.RunID, err)
		}

		ends, err := q.PullRequestEndsOfRun(ctx, store.PullRequestEndsOfRunParams(params))
		if err != nil {
			return nil, fmt.Errorf("counting what run %s's reviewed pull request did: %w", row.RunID, err)
		}

		out = append(out, heldReview{
			run: row.RunID, task: stall.TaskID, url: stall.PullRequest, latest: latest, ends: ends,
		})
	}

	return out, nil
}

func containsFold(list []string, s string) bool {
	return slices.ContainsFunc(list, func(v string) bool { return strings.EqualFold(v, s) })
}

// heldURLs lists the pull requests of held, each once.
func heldURLs(held []heldReview) []string {
	urls := make([]string, 0, len(held))
	for _, h := range held {
		if !containsFold(urls, h.url) {
			urls = append(urls, h.url)
		}
	}

	return urls
}

// confirmClosedReviews reads from the host each pull request an open Run is held on whose last word is closed, and
// returns those the host still says are closed, keyed by heldKey, with what the Run said of them (ends) when listed.
// One the host says is open again gets reopened written; one that could not be read is left out. Only a read that
// failed for a reason other than having nothing to read is returned as an error.
func (s *Service) confirmClosedReviews(ctx context.Context, read ReadPullRequest) (map[string]int64, error) {
	held, err := heldReviews(ctx, s.read())
	if err != nil {
		return nil, err
	}

	// Only the Runs that would finish now are worth a read; one that becomes quiet during the reads is read on the
	// next pass, since closeUnconfirmed keeps it open until then.
	now := s.clock.Now().UnixMilli()

	var closed []heldReview

	for _, h := range held {
		if h.latest != string(PullRequestClosed) {
			continue
		}

		settled, err := s.runSettled(ctx, s.read(), now, h.run)
		if err != nil {
			return nil, err
		}

		if settled {
			closed = append(closed, h)
		}
	}

	kindOf := registeredKind(ctx, s.read())
	confirmed := map[string]int64{}

	var errs []error

	for _, url := range heldURLs(closed) {
		var kind githost.Kind

		r, ok := githost.ParseRequest(url, func(host string) (githost.Kind, bool) {
			var known bool
			kind, known = kindOf(host)

			return kind, known
		})
		if !ok {
			continue
		}

		_, st, err := read(ctx, FollowedRequest{Kind: kind, Repo: r.Repo, Hint: &r})

		switch {
		case errors.Is(err, ErrCannotFollow), errors.Is(err, githost.ErrNoRequest),
			errors.Is(err, githost.ErrRequestGone):
		case err != nil:
			errs = append(errs, fmt.Errorf("reading pull request %s before finishing the runs held on it: %w", url, err))
		case st.Status == githost.RequestOpen:
			_, err := s.settleReviewedPullRequest(ctx, url, st, closed)
			errs = append(errs, err)
		default:
			for _, h := range closed {
				if strings.EqualFold(h.url, url) {
					confirmed[heldKey(h.run, h.url)] = h.ends
				}
			}
		}
	}

	return confirmed, errors.Join(errs...)
}

// closeUnconfirmed reports whether the Run is held on a pull request whose last word is closed and that close was not
// confirmed by this pass's read with nothing written on it since (confirmClosedReviews).
func closeUnconfirmed(ctx context.Context, q *store.Queries, id string, confirmed map[string]int64) (bool, error) {
	held, err := heldReviewsOf(ctx, q, []string{id})
	if err != nil {
		return false, err
	}

	for _, h := range held {
		if h.latest != string(PullRequestClosed) {
			continue
		}

		if ends, ok := confirmed[heldKey(h.run, h.url)]; !ok || ends != h.ends {
			return true, nil
		}
	}

	return false, nil
}

// settleReviewedPullRequest writes on each heldReview of url a pull_request escalation of what it did: merged or
// closed when the Run has not said so yet, reopened when the Run's last word is closed and it is open again. It says
// how many it wrote. A read of the host passes the heldReview listed before it read: a Run not among them, or whose
// pull request states changed since, is left as it is, since the read may be older than what changed them. A
// delivery passes nil. The escalation names no merge commit: a review waits for no CI on the base (MergedCIWaits).
func (s *Service) settleReviewedPullRequest(ctx context.Context, url string, st githost.RequestState,
	before []heldReview,
) (int, error) {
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

			if before != nil {
				i := slices.IndexFunc(before, func(b heldReview) bool { return heldKey(b.run, b.url) == heldKey(h.run, h.url) })
				if i < 0 {
					continue
				}

				ends, err := q.PullRequestEndsOfRun(ctx, store.PullRequestEndsOfRunParams{
					RunID: nullString(h.run), Url: h.url,
				})
				if err != nil {
					return fmt.Errorf("counting what run %s's reviewed pull request did: %w", h.run, err)
				}

				if ends != before[i].ends {
					continue // stale: something was written since the read began
				}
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
