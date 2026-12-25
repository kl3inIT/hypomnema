package orchestration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// A Dispatch whose account needs a login (issue #2895) moves its Task on, as OpenClaw rotates the profile, then falls
// back to the next model, on an auth failure (src/agents/embedded-agent-runner/run/failover-policy.ts:198-203,
// docs/concepts/model-failover.md "Which errors advance fallback"): to another account of the same entry, else to
// another entry of its chain. The Task is blocked only when neither is left, and the owner is told of the login
// either way.

// ChainHandoffNeedsAuth is the reason recorded on the event of the Dispatch a Task runs next on another entry of its
// chain, its own entry's login having been refused through the gateway.
const ChainHandoffNeedsAuth = "needs_auth"

// loginSkipped is why an entry of a chain whose login was refused is not placed.
const loginSkipped = ": skipped, its login was refused"

// loginRefused settles a Dispatch whose account needs a login.
func loginRefused(ctx context.Context, q *store.Queries, now int64, d store.Dispatch, conv store.Conversation,
	result *Result,
) error {
	// d was read before it settled, and the walk of the Task's attempts counts it by its status (refusedLogins).
	d.Status = string(DispatchFailed)
	d.FailureClass, d.SettledAt = nullString(string(FailureNeedsAuth)), sql.NullInt64{Int64: now, Valid: true}
	again, err := signedInSince(ctx, q, d, conv)
	if err != nil {
		return err
	}
	left, err := leftAfterLogin(ctx, q, now, d, conv, again)
	if err != nil {
		return err
	}

	var words string
	if result != nil {
		words = result.Summary
	}

	account := conv.AccountRef
	if account == profilestore.GatewayAccountRef {
		rows, err := q.LastRefusedAccountOfDispatch(ctx, d.ID)
		if err != nil {
			return fmt.Errorf("reading the refused account of %s: %w", d.ID, err)
		}
		if len(rows) > 0 {
			account = rows[0]
		}
	}

	if !left {
		if outside, err := isOutsideReview(ctx, q, d.TaskID); err != nil {
			return err
		} else if outside {
			return failTask(ctx, q, now, d.TaskID, "The provider refused the sign-in of every account left.")
		}

		_, e, err := moveTask(ctx, q, now, d.TaskID, TaskBlocked, BlockedNeedsAuth, "")
		if err != nil {
			return err
		}
		for key, value := range map[string]string{"message": words, "model": d.Model.String, "account": account} {
			if value != "" {
				e.payload[key] = value
			}
		}

		return emit(ctx, q, now, e)
	}

	// The account rests, so that no other Task is sent to it, and stays in use: only the owner's sign-in or the end of
	// the rest gives it work again. The gateway rests its own.
	reason := string(FailureNeedsAuth)
	if words != "" {
		reason = OffReason(words)
	}
	if !again {
		if err := coolAccount(ctx, q, now, d.ID, conv, d.Model.String, now+NeedsAuthCooldown.Milliseconds(),
			CoolingAuth, reason); err != nil {
			return err
		}
	}

	if err := emitEscalation(ctx, q, now, Escalation{
		Kind: EscalationNeedsLogin, DispatchID: d.ID, AccountRef: account, Reason: reason,
	}); err != nil {
		return err
	}

	return transitionTask(ctx, q, now, d.TaskID, TaskReady, BlockedNone, "")
}

// signedInSince reports whether the worker's own account may serve again from a moment after the Dispatch started
// (freed_at: signed in again, turned on, or its rest ended early), so that the refusal is of its old login (issue
// #2924), as TakeAccountOffSince reads it.
func signedInSince(ctx context.Context, q *store.Queries, d store.Dispatch, conv store.Conversation) (bool, error) {
	if conv.AccountRef == "" || conv.AccountRef == profilestore.GatewayAccountRef {
		return false, nil
	}
	account, err := q.GetAccount(ctx, conv.AccountRef)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading account %s: %w", conv.AccountRef, err)
	}
	started := d.CreatedAt
	if d.StartedAt.Valid {
		started = d.StartedAt.Int64
	}
	return account.FreedAt.Valid && account.FreedAt.Int64 > started, nil
}

// leftAfterLogin reports whether a Task whose Dispatch just ended needs_auth has something left to run on: another
// account of its entry, or another entry of its chain. An account or entry that only waits for a limit is left. None
// is at MaxTaskAttempts, nor once a request to a service was approved for the Task (mayHandOff).
func leftAfterLogin(ctx context.Context, q *store.Queries, now int64, d store.Dispatch, conv store.Conversation,
	signedInAgain bool,
) (bool, error) {
	task, err := q.GetTask(ctx, d.TaskID)
	if err != nil {
		return false, notFound(err, "task", d.TaskID)
	}
	if task.Attempts >= MaxTaskAttempts {
		return false, nil
	}
	may, err := handoffWithoutApprovedWrites(ctx, q, task.ID)
	if err != nil || !may {
		return false, err
	}
	p, err := loadParts(ctx, q, now, (*placement).loadAccounts, (*placement).loadLogins)
	if err != nil {
		return false, err
	}

	if conv.AccountRef != profilestore.GatewayAccountRef {
		accounts, _ := accountsOf(conv.Runtime)
		if !signedInAgain {
			key := [2]string{accounts, conv.AccountRef}
			p.cooling[key], p.codes[key] = now+NeedsAuthCooldown.Milliseconds(), CoolingAuth
		}
		if p.workerAccountLeft(conv.Runtime) {
			return true, nil
		}
	}

	if d.RoleChain == "" || strictRuntime(task) {
		return false, nil
	}

	return entryLeft(ctx, q, p, task, d)
}

// workerAccountLeft reports whether an account a worker of the runtime may run under will serve without the owner.
func (p *placement) workerAccountLeft(runtime string) bool {
	return slices.ContainsFunc(p.accounts, func(a store.Account) bool {
		return workerAccount(runtime, a) && !p.accountGoneForGood(runtime, a.ID)
	})
}

// entryLeft reports whether the chain of the Task as it is now has an entry it may still run on.
func entryLeft(ctx context.Context, q *store.Queries, p *placement, task store.Task, last store.Dispatch,
) (bool, error) {
	version, err := q.GetProfileVersion(ctx, last.ProfileVersionID.String)
	if err != nil {
		return false, notFound(err, "profile version", last.ProfileVersionID.String)
	}
	current, version, err := currentChain(ctx, q, task, version)
	switch {
	case errors.Is(err, ErrInvalid) || errors.Is(err, ErrNotFound) || errors.Is(err, profilestore.ErrRoleEntry):
		return false, nil
	case err != nil:
		return false, err
	}
	vendors, err := entryVendors(ctx, q, current)
	if err != nil {
		return false, err
	}
	refused, err := refusedVendors(ctx, q, last)
	if err != nil {
		return false, err
	}
	logins, err := refusedLogins(ctx, q, task, last)
	if err != nil {
		return false, err
	}

	for index, entry := range current {
		if vendor := vendors[entry]; vendor != "" && refused[vendor] {
			continue
		}
		r, err := resolveRoleEntry(ctx, q, version, task, current, index)
		if errors.Is(err, profilestore.ErrRoleEntry) {
			continue
		}
		if err != nil {
			return false, err
		}
		if p.loginStillRefused(r, logins[entry]) {
			continue
		}
		if r.gateway && p.gatewayHasAccount(r.accounts) && p.gatewayLoginRequiredUntil(r) == 0 ||
			!r.gateway && p.workerAccountLeft(r.runtime) {
			return true, nil
		}
	}

	return false, nil
}

// refusedLogins are the chain entries whose login was refused through the gateway, which had tried every account of
// theirs, to when, among the Task's attempts in a row: the owner's reopen starts them again (ResetTaskFailures). An
// entry whose worker ran under an account of its own is left out: that account's rest speaks for it.
func refusedLogins(ctx context.Context, q *store.Queries, task store.Task, last store.Dispatch,
) (map[profilestore.RoleEntry]int64, error) {
	refused := map[profilestore.RoleEntry]int64{}
	if last.ID == "" {
		return refused, nil
	}

	for cur, left := last, task.Attempts; left > 0; {
		// The Dispatches Task.Attempts counts (attemptsUsed): one that expired in the queue is none.
		if status := DispatchStatus(cur.Status); status == DispatchFailed || status == DispatchAbandoned {
			left--
		}
		if FailureClass(cur.FailureClass.String) == FailureNeedsAuth {
			conv, err := q.GetConversation(ctx, cur.ConversationID)
			if err != nil {
				return nil, notFound(err, "conversation", cur.ConversationID)
			}
			if entry, ok := dispatchRoleEntry(cur); ok && conv.AccountRef == profilestore.GatewayAccountRef {
				refused[entry] = max(refused[entry], cur.SettledAt.Int64)
			}
		}

		prev, err := q.PreviousDispatchOfTask(ctx, cur.ID)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("reading the previous dispatch of %s: %w", cur.ID, err)
		}
		cur = prev
	}

	return refused, nil
}

// refusedLoginsOfTask is refusedLogins from the Task's last Dispatch.
func refusedLoginsOfTask(ctx context.Context, q *store.Queries, task store.Task,
) (map[profilestore.RoleEntry]int64, error) {
	if task.Attempts == 0 {
		return map[profilestore.RoleEntry]int64{}, nil
	}
	last, err := q.LastDispatchOfTask(ctx, task.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("reading the last dispatch of task %s: %w", task.ID, err)
	}

	return refusedLogins(ctx, q, task, last)
}

// loginStillRefused reports whether an entry whose login was refused at a moment, 0 for never, has had no account
// signed in, added or turned on since.
func (p *placement) loginStillRefused(r resolved, at int64) bool {
	return at != 0 && !p.freedSince(r.freedBy(), at)
}
