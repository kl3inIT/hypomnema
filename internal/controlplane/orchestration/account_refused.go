package orchestration

import (
	"context"
	"fmt"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// An account the vendor refused for good (issue #1763). The gateway reads it of Claude accounts only: a revoked token
// that a refresh does not bring back, or a 403 permission_error saying the account's organization is disabled. The
// one account is taken out of use, with the vendor's code and short message and when, until the owner turns it on
// again (EnableAccount), as sub2api keeps the error of an account refused for good and stops scheduling it
// (backend/internal/service/ratelimit_service.go:433-583, handleAuthError then SetError). Unlike a deactivated
// workspace (workspace_off.go), no other account goes with it: Anthropic refuses an account, not its siblings. No
// Inbox item is added: the Models page shows it as refused for good (issue #2806).

// OffAccountRefused is why an account is off when its vendor refused it for good (Account.OffCode).
const OffAccountRefused = "account_refused"

// AccountOff is an account after TakeAccountOff.
type AccountOff struct {
	// Taken says this call took it out of use; false when a cause already had.
	Taken bool
}

// RefusedToken is the token set of an account its vendor refused: the vault secret it is kept in and its version.
type RefusedToken struct {
	Secret  string
	Version int
}

// TakeAccountOff takes one account of runtime out of use because its vendor refused it for good, keeping reason (the
// provider's code and message) short and without secrets, but only while refused is still the account's current token
// set: a refusal of a version the owner has since signed in over records nothing. An account already off for a cause
// stays as it is, its time and words included.
func (s *Service) TakeAccountOff(
	ctx context.Context, runtime, accountID string, refused RefusedToken, reason string,
) (AccountOff, error) {
	acct, err := s.read().GetAccount(ctx, accountID)
	if err != nil {
		return AccountOff{}, notFound(err, "account", accountID)
	}

	if acct.Runtime != runtime {
		return AccountOff{}, fmt.Errorf("%w: account %s is not a %s account", ErrInvalid, accountID, runtime)
	}

	reason = OffReason(reason)

	var out AccountOff

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		n, err := q.TakeAccountOff(ctx, store.TakeAccountOffParams{
			Now: now, OffCode: nullString(OffAccountRefused), OffReason: nullString(reason), ID: accountID,
			Runtime: runtime, SecretName: refused.Secret, Version: int64(refused.Version),
		})
		if err != nil {
			return fmt.Errorf("taking account %s out of use: %w", accountID, err)
		}

		out.Taken = n > 0

		return nil
	})
	if err != nil {
		return AccountOff{}, err
	}

	return out, nil
}

// Lifetime says how long an account served, from when it was added to when it went off (issue #1763), in days and
// hours, or hours and minutes under a day: "2d 4h", "5h 12m", "45m". The Models page counts it the same way.
func Lifetime(d time.Duration) string {
	d = max(d, 0).Truncate(time.Minute)

	days, hours, minutes := int(d/(24*time.Hour)), int(d%(24*time.Hour)/time.Hour), int(d%time.Hour/time.Minute)

	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh", days, hours)
	case hours > 0:
		return fmt.Sprintf("%dh %dm", hours, minutes)
	default:
		return fmt.Sprintf("%dm", minutes)
	}
}
