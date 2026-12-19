package orchestration

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// limited reports whether a Dispatch failed on a rate or usage limit. One whose account was refused for good (cooling
// code auth: a ban) is not, though its worker reports it as rate_limited: its account is off and the next one serves,
// so it counts toward no entry's rate-limit retries (issue #2401).
func limited(d store.Dispatch) bool {
	if DispatchStatus(d.Status) != DispatchFailed || FailureClass(d.FailureClass.String) != FailureRateLimited {
		return false
	}

	var r Result
	if d.Result.Valid && json.Unmarshal([]byte(d.Result.String), &r) == nil && r.CoolingCode == CoolingAuth {
		return false
	}

	return true
}

// entryRateLimitState reports whether the chain entry that last ran on has
// exhausted its consecutive rate_limited retry budget (issue #1827), and returns
// the set of worker accounts already tried in that consecutive streak so a
// non-gateway entry can still try any untried free account before falling back
// down the chain (issue #2866).
func entryRateLimitState(
	ctx context.Context, q *store.Queries, last store.Dispatch, entry profilestore.RoleEntry,
) (bool, map[string]bool, error) {
	if !limited(last) {
		return false, nil, nil
	}
	streak := []store.Dispatch{last}
	cur := last
	for len(streak) < MaxTaskAttempts {
		prev, err := q.PreviousDispatchOfTask(ctx, cur.ID)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return false, nil, fmt.Errorf("reading previous dispatch of %s: %w", cur.ID, err)
		}
		if !limited(prev) {
			break
		}
		prevEntry, ok := dispatchRoleEntry(prev)
		if !ok || prevEntry != entry {
			break
		}
		streak = append(streak, prev)
		cur = prev
	}
	exhausted := rateLimitStreakExhausted(streak)
	if !exhausted {
		return false, nil, nil
	}
	tried := make(map[string]bool, len(streak))
	for _, d := range streak {
		conv, err := q.GetConversation(ctx, d.ConversationID)
		if err != nil {
			return false, nil, fmt.Errorf("reading conversation %s: %w", d.ConversationID, err)
		}
		if conv.AccountRef != "" && conv.AccountRef != profilestore.GatewayAccountRef {
			tried[conv.AccountRef] = true
		}
	}
	return true, tried, nil
}

// exhaustedRateLimitEntries returns the chain entries that exhausted their
// rate_limited retry budget during the Task's current uninterrupted trailing
// sequence of rate_limited Dispatches, mapped to each entry's latest
// settled_at and latest resets_at (issue #1827). placeEarlierEntry uses this so
// a Task that already advanced past a moving-reset entry does not bounce back
// to it unless a new account was freed since (#1424) or its rest ended since
// (#2666).
func exhaustedRateLimitEntries(
	ctx context.Context, q *store.Queries, last store.Dispatch, chainLen int,
) (map[profilestore.RoleEntry]exhaustedEntry, error) {
	out := map[profilestore.RoleEntry]exhaustedEntry{}
	if !limited(last) {
		return out, nil
	}
	limit := max(chainLen*RateLimitEntryRetries*4, 32)
	byEntry := map[profilestore.RoleEntry][]store.Dispatch{}
	cur := last
	for range limit {
		if !limited(cur) {
			break
		}
		if entry, ok := dispatchRoleEntry(cur); ok {
			byEntry[entry] = append(byEntry[entry], cur)
		}
		prev, err := q.PreviousDispatchOfTask(ctx, cur.ID)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("reading previous dispatch of %s: %w", cur.ID, err)
		}
		cur = prev
	}
	for entry, streak := range byEntry {
		if rateLimitStreakExhausted(streak) {
			// streak is newest-first, so streak[0] holds the latest settled_at.
			e := exhaustedEntry{settledAt: streak[0].SettledAt.Int64}
			for _, d := range streak {
				if d.ResetsAt.Valid {
					e.resetsAt = max(e.resetsAt, d.ResetsAt.Int64)
				}
			}
			out[entry] = e
		}
	}
	return out, nil
}

// exhaustedEntry is when an entry's last rate-limited Dispatch settled, and the latest reset its streak was given (0
// when none was).
type exhaustedEntry struct{ settledAt, resetsAt int64 }

// restEndedSince reports whether the entry's latest reset came after a moment and has passed: the entry rested past
// that moment and is free of that rest now, as an account freed after it is (freedSince).
func (e exhaustedEntry) restEndedSince(at, now int64) bool {
	return e.resetsAt > at && e.resetsAt <= now
}

// rateLimitStreakExhausted reports whether a newest-first slice of consecutive
// rate_limited Dispatches on the same chain entry has exhausted the entry's
// retry budget.
func rateLimitStreakExhausted(streak []store.Dispatch) bool {
	if len(streak) < 2 {
		return false
	}
	if len(streak) >= RateLimitEntryRetries {
		return true
	}
	// Moving reset: a newer attempt's reset moved strictly later than an older
	// attempt's reset on the same entry.
	for i := range len(streak) - 1 {
		newer, older := streak[i], streak[i+1]
		if newer.ResetsAt.Valid && older.ResetsAt.Valid && newer.ResetsAt.Int64 > older.ResetsAt.Int64 {
			return true
		}
	}
	// Accumulated wait across the streak reaches RateLimitEntryMaxWait.
	var waited int64
	for _, d := range streak {
		if d.ResetsAt.Valid && d.SettledAt.Valid && d.ResetsAt.Int64 > d.SettledAt.Int64 {
			waited += d.ResetsAt.Int64 - d.SettledAt.Int64
		}
	}
	return waited >= RateLimitEntryMaxWait.Milliseconds()
}

func dispatchRoleEntry(d store.Dispatch) (profilestore.RoleEntry, bool) {
	if d.RoleChain == "" {
		return profilestore.RoleEntry{}, false
	}
	chain, err := dispatchRoleChain(d)
	if err != nil {
		return profilestore.RoleEntry{}, false
	}
	return chain[d.ChainEntry.Int64-1], true
}
