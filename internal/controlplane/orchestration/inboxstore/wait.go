package inboxstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/storeerr"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// A Bot that waits for the owner's word (issue #3023, row 10) says so as a to-do of his, marked with what it waits
// for: it needs him, so its push goes out once and the Inbox shows it until it is closed. Hermes marks the work item
// that is blocked, with the reason, and notifies (kanban_block, kind needs_input).

// MaxWaitHolds bounds the pull requests one wait names.
const MaxWaitHolds = 100

// Wait is what a Bot waits for the owner's word on.
type Wait struct {
	// Key is the Bot's short name of the thing waited for: adding it again updates the open item.
	Key string `json:"key"`
	// Holds are the addresses of the finished pull requests held for it, which are then not told of on their own.
	Holds []string `json:"holds,omitempty"`
	// Chat is the chat the Bot waits in, taken from its session: the push opens it.
	Chat string `json:"chat,omitempty"`
}

// checkWait checks a new wait and gives it trimmed.
func checkWait(actor Actor, n NewTodo) (Wait, error) {
	w := Wait{Key: strings.TrimSpace(n.Wait.Key), Chat: n.Wait.Chat}

	switch {
	case actor.Kind != Bot || n.Assignee.Kind != Me || n.State != Open:
		return Wait{}, fmt.Errorf("%w: a Bot waits for the owner: the item is open and his", storeerr.ErrInvalid)
	case n.Source.Kind != FromChat && n.Source.Kind != FromRoutine:
		return Wait{}, fmt.Errorf("%w: a wait is the Bot's own, from its chat or Routine's run", storeerr.ErrInvalid)
	case n.WhyOpen != "" || n.WaitingOn != nil || n.Draft != "" || n.IdempotencyKey != "":
		return Wait{}, fmt.Errorf("%w: a wait takes no why_open, waiting_on, draft or idempotency key", storeerr.ErrInvalid)
	case w.Key == "" || utf8.RuneCountInString(w.Key) > MaxKey:
		return Wait{}, fmt.Errorf("%w: name what you wait for with a key of at most %d characters", storeerr.ErrInvalid,
			MaxKey)
	case len(n.Wait.Holds) > MaxWaitHolds:
		return Wait{}, fmt.Errorf("%w: a wait holds at most %d pull requests", storeerr.ErrInvalid, MaxWaitHolds)
	}

	for _, held := range n.Wait.Holds {
		held = strings.TrimSuffix(strings.TrimSpace(held), "/")

		u, err := url.Parse(held)
		if err != nil || u.Scheme != "https" || u.Host == "" || strings.Count(u.Path, "/") < 4 {
			return Wait{}, fmt.Errorf("%w: %q is not the address of a pull request", storeerr.ErrInvalid, held)
		}

		if !holds(w, held) {
			w.Holds = append(w.Holds, held)
		}
	}

	return w, nil
}

func holds(w Wait, address string) bool {
	return slices.ContainsFunc(w.Holds, func(h string) bool { return strings.EqualFold(h, address) })
}

// waitAgain updates the Bot's open wait for the same thing with the new words and pull requests, and gives its id;
// empty when it waits for no such thing. Nothing is pushed: the owner was told.
func (s *Store) waitAgain(ctx context.Context, q *store.Queries, now int64, actor Actor, n NewTodo, w Wait,
) (string, error) {
	rows, err := q.ListWaitsOfBot(ctx, actor.ID)
	if err != nil {
		return "", fmt.Errorf("reading the Bot's open waits: %w", err)
	}

	for _, row := range rows {
		had, err := waitOf(row.Wait.String)
		if err != nil {
			return "", err
		}

		if !strings.EqualFold(had.Key, w.Key) {
			continue
		}

		// The Bot keeps the name it gave first, and the chat the owner was sent to.
		w.Key, w.Chat = had.Key, had.Chat
		if w.Holds, err = stillHeld(ctx, q, had, w.Holds); err != nil {
			return "", err
		}

		column, err := waitJSON(w)
		if err != nil {
			return "", err
		}

		c := Change{Actor: actor, ID: row.ID, Revision: int(row.Revision), Chat: n.Chat, Attempt: row.WorkAttempt.String}
		_, err = s.changeTx(ctx, q, now, c, EventEdited, func(_ *store.Queries, _ store.Todo, next *store.Todo,
			_ int64,
		) (map[string]any, error) {
			next.Title, next.Wait = n.Title, column
			if n.Notes != "" {
				next.Notes = n.Notes
			}

			return map[string]any{}, nil
		})

		return row.ID, err
	}

	return "", nil
}

// stillHeld adds what a wait is added again with to what it held. One leaves the list once the last read found it
// merged or closed: it needs no silence, and the bound is on what is still held.
func stillHeld(ctx context.Context, q *store.Queries, had Wait, more []string) ([]string, error) {
	all := Wait{Holds: slices.Clone(had.Holds)}
	for _, address := range more {
		if !holds(all, address) {
			all.Holds = append(all.Holds, address)
		}
	}

	var held []string

	for _, address := range all.Holds {
		state, err := q.LastPullRequestState(ctx, address)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("reading the state of %s: %w", address, err)
		}

		if state == "" || state == string(githost.RequestOpen) {
			held = append(held, address)
		}
	}

	if len(held) > MaxWaitHolds {
		return nil, fmt.Errorf("%w: a wait holds at most %d pull requests", storeerr.ErrInvalid, MaxWaitHolds)
	}

	return held, nil
}

func waitJSON(w Wait) (sql.NullString, error) {
	b, err := json.Marshal(w)
	if err != nil {
		return sql.NullString{}, fmt.Errorf("writing the wait: %w", err)
	}

	return sql.NullString{String: string(b), Valid: true}, nil
}

func waitOf(column string) (Wait, error) {
	var w Wait
	if err := json.Unmarshal([]byte(column), &w); err != nil {
		return Wait{}, fmt.Errorf("reading a wait: %w", err)
	}

	return w, nil
}
