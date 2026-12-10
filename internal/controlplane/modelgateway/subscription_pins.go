package modelgateway

import (
	"context"
	"fmt"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/internal/store"
)

// SubscriptionPin is the account a conversation of a subscription runtime was last served on, by its session or
// its prefix's digest (issue #2547; subscription/pins.go). The store holds digests only, never a prompt.
type SubscriptionPin struct {
	Runtime   string
	Kind      string
	Key       string
	AccountID string
	UsedAt    time.Time
}

// SubscriptionPins gives every stored pin, so a restarted control plane keeps its warm conversations on their
// accounts.
func (s *Service) SubscriptionPins(ctx context.Context) ([]SubscriptionPin, error) {
	rows, err := s.read().ListSubscriptionPins(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the subscription pins: %w", err)
	}

	out := make([]SubscriptionPin, 0, len(rows))
	for _, r := range rows {
		out = append(out, SubscriptionPin{
			Runtime: r.Runtime, Kind: r.Kind, Key: r.PinKey, AccountID: r.AccountID, UsedAt: time.UnixMilli(r.UsedAt).UTC(),
		})
	}

	return out, nil
}

// SaveSubscriptionPin stores a pin; one older than the stored pin of its key changes nothing.
func (s *Service) SaveSubscriptionPin(ctx context.Context, p SubscriptionPin) error {
	if err := store.New(s.db).UpsertSubscriptionPin(ctx, store.UpsertSubscriptionPinParams{
		Runtime: p.Runtime, Kind: p.Kind, PinKey: p.Key, AccountID: p.AccountID, UsedAt: p.UsedAt.UnixMilli(),
	}); err != nil {
		return fmt.Errorf("storing a subscription pin: %w", err)
	}

	return nil
}

// ForgetSubscriptionPins removes the pins of a kind last used before a moment.
func (s *Service) ForgetSubscriptionPins(ctx context.Context, kind string, before time.Time) error {
	if err := store.New(s.db).DeleteSubscriptionPinsBefore(ctx, store.DeleteSubscriptionPinsBeforeParams{
		Kind: kind, Before: before.UnixMilli(),
	}); err != nil {
		return fmt.Errorf("removing old subscription pins: %w", err)
	}

	return nil
}
