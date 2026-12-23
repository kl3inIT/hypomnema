package orchestration

import (
	"context"
	"log/slog"
)

// Housekeep makes one pass of the retention clean-up.
func (s *Service) Housekeep(context.Context) error { return nil }

// HousekeepLoop runs Housekeep until ctx ends.
func (s *Service) HousekeepLoop(ctx context.Context, _ *slog.Logger) { <-ctx.Done() }

func (s *Service) dispatchesWithOldItems(context.Context, int64) ([]string, error) { return nil, nil }

func (s *Service) dropItems(context.Context, []string, int64) (bool, error) { return false, nil }
