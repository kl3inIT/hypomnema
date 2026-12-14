package orchestration

import (
	"context"
	"fmt"
	"time"

	store "github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// NoCredentialsCooldown is how long an account rests after its token pair could not be given to a worker's offer.
// An account the vendor refused for good rests longer, by the vault's login-required mark (issue #2724).
const NoCredentialsCooldown = 5 * time.Minute

// WithdrawOffer takes back a queued Dispatch whose offer cannot go out as it stands: the account it was placed under
// gave no credentials for its worker (issue #2724). The Dispatch ends expired, so no failure is counted against its
// Task, which is ready again; the account rests meanwhile, so placement takes another account of the runtime, or the
// next entry of the Task's chain, as it does for a cooling account. A Dispatch the node already took is left alone.
func (s *Service) WithdrawOffer(ctx context.Context, dispatchID, reason string) error {
	return s.write(ctx, func(q *store.Queries, now int64) error {
		d, err := q.GetDispatch(ctx, dispatchID)
		if err != nil {
			return notFound(err, "dispatch", dispatchID)
		}

		if DispatchStatus(d.Status) != DispatchQueued {
			return nil
		}

		conv, err := q.GetConversation(ctx, d.ConversationID)
		if err != nil {
			return notFound(err, "conversation", d.ConversationID)
		}

		accounts, _ := accountsOf(conv.Runtime)
		if conv.AccountRef != "" {
			if err := q.UpsertCooldown(ctx, store.UpsertCooldownParams{
				Runtime: accounts, AccountRef: conv.AccountRef, Until: now + NoCredentialsCooldown.Milliseconds(),
				Code: CoolingAuth, Reason: OffReason(reason),
			}); err != nil {
				return fmt.Errorf("resting account %s: %w", conv.AccountRef, err)
			}
		}

		return s.settle(ctx, q, now, d, DispatchExpired, FailureNone, nil, nil, true)
	})
}
