package modelgateway

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/internal/store"
)

// The gateway's own clean-up (issue #628), as Coder's dbpurge deletes expired API keys and old rows on a schedule
// (coderd/database/dbpurge/dbpurge.go) and LiteLLM keeps spend logs for a set time. usageKept is how long a request
// is kept: the longest period the Usage page shows, 30 days from the viewer's midnight, and a day to spare.
const (
	usageKept  = 31 * 24 * time.Hour
	purgeEvery = 24 * time.Hour
	purgeFirst = 10 * time.Minute
	// purgeBatch is how many rows one transaction of the clean-up deletes at most, Hermes's _PRUNE_TX_BATCH
	// (persistence/sqlite/housekeeping/maintenance.py).
	purgeBatch = 200
)

// Purged is what one clean-up deleted.
type Purged struct {
	Requests, Keys, LimitReadings int64
}

// Purge deletes requests and limit readings older than usageKept, then each revoked key no request names any more.
// Every batch is its own transaction, so other writers get the database in between, and what was deleted stays
// deleted when a later batch fails. The counts are what was committed.
func (s *Service) Purge(ctx context.Context) (Purged, error) {
	var (
		out Purged
		err error
	)

	before := s.clock.Now().Add(-usageKept).UnixMilli()

	if out.Requests, err = s.purgeRequests(ctx, before); err != nil {
		return out, fmt.Errorf("deleting old requests: %w", err)
	}

	if out.Keys, err = s.purgeKeys(ctx); err != nil {
		return out, fmt.Errorf("deleting revoked keys: %w", err)
	}

	if out.LimitReadings, err = s.purgeLimitReadings(ctx, before); err != nil {
		return out, fmt.Errorf("deleting old limit readings: %w", err)
	}

	return out, nil
}

func (s *Service) purgeRequests(ctx context.Context, before int64) (total int64, err error) {
	for {
		var n int64

		if err := s.write(ctx, func(q *store.Queries, _ int64) (err error) {
			n, err = q.DeleteGatewayUsageBefore(ctx, store.DeleteGatewayUsageBeforeParams{Before: before, Batch: purgeBatch})
			return err
		}); err != nil {
			return total, err
		}

		if total += n; n < purgeBatch {
			return total, nil
		}
	}
}

// purgeKeys finds the keys on a read connection, as that reads every revoked key, then deletes them in batches.
func (s *Service) purgeKeys(ctx context.Context) (total int64, err error) {
	ids, err := s.read().ListUnusedRevokedGatewayKeys(ctx)
	if err != nil {
		return 0, err
	}

	for batch := range slices.Chunk(ids, purgeBatch) {
		var n int64

		if err := s.write(ctx, func(q *store.Queries, _ int64) (err error) {
			n, err = q.DeleteUnusedRevokedGatewayKeys(ctx, batch)
			return err
		}); err != nil {
			return total, err
		}

		total += n
	}

	return total, nil
}

func (s *Service) purgeLimitReadings(ctx context.Context, before int64) (total int64, err error) {
	for {
		var n int64

		if err := s.write(ctx, func(q *store.Queries, _ int64) (err error) {
			n, err = q.DeleteSubscriptionLimitReadingsBefore(ctx,
				store.DeleteSubscriptionLimitReadingsBeforeParams{Before: before, Batch: purgeBatch})
			return err
		}); err != nil {
			return total, err
		}

		if total += n; n < purgeBatch {
			return total, nil
		}
	}
}

// PurgeLoop cleans up a while after the start and then once a day, until ctx ends.
func (s *Service) PurgeLoop(ctx context.Context, logger *slog.Logger) {
	timer := time.NewTimer(purgeFirst)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}

		started := time.Now()
		purged, err := s.Purge(ctx)
		counts := []any{
			slog.Int64("requests", purged.Requests), slog.Int64("keys", purged.Keys),
			slog.Int64("limit_readings", purged.LimitReadings),
			slog.Int64("duration_ms", time.Since(started).Milliseconds()),
		}

		switch {
		case err != nil:
			logger.WarnContext(ctx, "the gateway's clean-up failed", append(counts,
				slog.String("event", "gateway.purge_failed"), slog.String("error", err.Error()))...)
		case purged != Purged{}:
			logger.InfoContext(ctx, "the gateway deleted old usage, revoked keys or limit readings",
				append(counts, slog.String("event", "gateway.purged"))...)
		}

		timer.Reset(purgeEvery)
	}
}
