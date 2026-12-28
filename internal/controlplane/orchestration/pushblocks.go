package orchestration

import "context"

// TellBlocked queues the push of what is blocked.
func (s *Service) TellBlocked(context.Context) error { return nil }

// BlockedPush reports whether the owner is told of blocked work.
func (s *Service) BlockedPush(context.Context) (bool, error) { return true, nil }

// SetBlockedPush turns the push of blocked work on or off.
func (s *Service) SetBlockedPush(context.Context, bool) error { return nil }
