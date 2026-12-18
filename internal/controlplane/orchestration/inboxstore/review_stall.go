package inboxstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

const reviewStallTitlePrefix = "Review limit reached"

var reviewStallActor = Actor{Kind: System, ID: "review-stall"}

// AddReviewStallTx opens one owner item per Run and head, in the transaction that records the stall.
// A closed report keeps its identity, so another review of the same head cannot open a second one.
func (s *Store) AddReviewStallTx(ctx context.Context, q *store.Queries, now int64, runID, chatID, head, pr, notes,
	report string,
) (string, error) {
	if head != "" {
		n, err := q.CountReviewStallTodosOfHead(ctx, store.CountReviewStallTodosOfHeadParams{
			RunID: runID, HeadSha: head,
		})
		if err != nil {
			return "", fmt.Errorf("checking for an existing review stall to-do: %w", err)
		}
		if n > 0 {
			return "", nil
		}
	}

	source, sourceID := FromChat, chatID
	if sourceID == "" {
		source, sourceID = FromRoutine, runID
	}
	ref, err := optionalJSON(&Link{Kind: LinkURL, Ref: pr, Label: "Pull request"})
	if err != nil {
		return "", err
	}

	// Keep the notes limit for user edits. Overflow from a review is still rendered as part of the body.
	longReport := ""
	if utf8.RuneCountInString(notes)+2+utf8.RuneCountInString(report) > MaxNotes {
		longReport = report
	} else {
		notes += "\n\n" + report
	}

	due, err := s.todayDue(now)
	if err != nil {
		return "", fmt.Errorf("computing the review stall due date: %w", err)
	}

	id := s.newID("tdo")
	if err := q.InsertTodo(ctx, store.InsertTodoParams{
		ID: id, Title: reviewStallTitle(pr), Notes: notes,
		DueKind: due.kind, DueDate: due.date, DueZone: due.zone, DueAt: due.at, OverdueAt: due.overdueAt,
		AssigneeKind: Me, State: Open, SourceKind: source, SourceID: sourceID, SourceRef: ref,
		CreatedByKind: reviewStallActor.Kind, CreatedBy: reviewStallActor.ID, Now: now,
	}); err != nil {
		return "", fmt.Errorf("adding the review stall to-do: %w", err)
	}
	if err := q.InsertReviewStallTodo(ctx, store.InsertReviewStallTodoParams{
		RunID: runID, HeadSha: nullString(head), PullRequest: pr, TodoID: id, LongReport: longReport,
	}); err != nil {
		return "", fmt.Errorf("linking the review stall to-do: %w", err)
	}
	row, err := q.GetTodo(ctx, id)
	if err != nil {
		return "", fmt.Errorf("reading the review stall to-do: %w", err)
	}
	if err := addEvent(ctx, q, id, now, 1, reviewStallActor, EventCreated, map[string]any{}, fields(row)); err != nil {
		return "", err
	}
	if err := queuePush(ctx, q, now, reviewStallActor, id); err != nil {
		return "", err
	}
	return id, nil
}

// CloseRunReviewStallsTx retires the Run's reports when its work or status changes.
func (s *Store) CloseRunReviewStallsTx(ctx context.Context, q *store.Queries, now int64, runID, reason string) error {
	items, err := q.OpenReviewStallTodosOfRun(ctx, runID)
	if err != nil {
		return fmt.Errorf("reading the Run's review stall to-dos: %w", err)
	}
	return s.closeReviewStalls(ctx, q, now, items, reason)
}

// CloseMergedReviewStallsTx retires every report for the merged pull request.
func (s *Store) CloseMergedReviewStallsTx(ctx context.Context, q *store.Queries, now int64, pr string) error {
	items, err := q.OpenReviewStallTodosOfRequest(ctx, pr)
	if err != nil {
		return fmt.Errorf("reading the merged pull request's review stall to-dos: %w", err)
	}
	return s.closeReviewStalls(ctx, q, now, items, "The pull request merged.")
}

func (s *Store) closeReviewStalls(ctx context.Context, q *store.Queries, now int64, items []store.Todo, reason string,
) error {
	for _, item := range items {
		change := Change{Actor: reviewStallActor, ID: item.ID, Revision: int(item.Revision)}
		if _, err := s.changeTx(ctx, q, now, change, EventState,
			func(_ *store.Queries, _ store.Todo, next *store.Todo, now int64) (map[string]any, error) {
				next.State = Dropped
				closeFields(next, reviewStallActor, "", reason, "[]", now)
				return reasonOf(reason), nil
			}); err != nil {
			return err
		}
	}
	return nil
}

// reviewStallCoordinator resolves the Run's current chat without treating it as an item-specific Bot chat.
func reviewStallCoordinator(ctx context.Context, q *store.Queries, item store.Todo,
) (store.ReviewStallCoordinatorRow, error) {
	if item.State != Open || item.AssigneeKind != Me ||
		item.CreatedByKind != reviewStallActor.Kind || item.CreatedBy != reviewStallActor.ID {
		return store.ReviewStallCoordinatorRow{}, nil
	}

	coordinator, err := q.ReviewStallCoordinator(ctx, item.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return coordinator, fmt.Errorf("reading the review stall's coordinator: %w", err)
	}
	return coordinator, nil
}

func appendReviewReport(t *Todo, report string) {
	if report != "" {
		t.Notes += "\n\n" + report
	}
}

// reviewStallTitle names the pull request in the Inbox item's title (issue #2833):
// "Review limit reached: owner/repo#N" for GitHub, "Review limit reached: group/proj!N" for GitLab,
// or the base title plus the URL's tail when the URL cannot be parsed, kept within MaxTitle runes.
func reviewStallTitle(pr string) string {
	pr = strings.TrimSpace(pr)
	if pr == "" {
		return reviewStallTitlePrefix
	}

	var label string
	if req, ok := githost.ParseRequest(pr, func(string) (githost.Kind, bool) { return githost.GitHub, true }); ok {
		label = fmt.Sprintf("%s#%d", req.Repo.Path, req.Number)
	} else if req, ok := githost.ParseRequest(pr, func(string) (githost.Kind, bool) { return githost.GitLab, true }); ok {
		label = fmt.Sprintf("%s!%d", req.Repo.Path, req.Number)
	} else {
		label = urlTail(pr)
	}

	if label == "" {
		return reviewStallTitlePrefix
	}

	prefix := reviewStallTitlePrefix + ": "
	budget := MaxTitle - utf8.RuneCountInString(prefix)
	if utf8.RuneCountInString(label) > budget {
		runes := []rune(label)
		label = string(runes[len(runes)-budget:])
	}

	return prefix + label
}

func urlTail(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		if tail := strings.Trim(u.Path, "/"); tail != "" {
			return tail
		}
	}

	return raw
}

func (s *Store) todayDue(now int64) (dueColumns, error) {
	loc := s.ownerZone
	if loc == nil {
		loc = time.UTC
	}

	date := time.UnixMilli(now).In(loc).Format(time.DateOnly)

	return dueRow(Due{Kind: DueDate, Date: date, Zone: loc.String()})
}
