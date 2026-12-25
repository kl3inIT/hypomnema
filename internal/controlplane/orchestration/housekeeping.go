package orchestration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// HousekeepLoop runs Housekeep HousekeepFirst after the start and then HousekeepEvery after the end of each pass, until
// ctx ends. A pass that fails is logged, and the next one tries again.
func (s *Service) HousekeepLoop(ctx context.Context, logger *slog.Logger) {
	timer := time.NewTimer(HousekeepFirst)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}

		if err := loopErr(ctx, s.Housekeep(ctx)); err != nil {
			logger.WarnContext(ctx, "the retention clean-up failed",
				slog.String("event", "orchestration.housekeeping_failed"), slog.String("error", err.Error()))
		}

		timer.Reset(HousekeepEvery)
	}
}

// Housekeep makes one pass over what is only kept for a time: old and surplus receipts, the transcript items of
// Dispatches settled ItemRetention ago, and the vault versions kept to mask them. Each batch is a transaction of its
// own, opened only when the read pool shows work.
func (s *Service) Housekeep(ctx context.Context) error {
	now := s.clock.Now()
	receiptsBefore := now.Add(-ReceiptRetention).UnixMilli()
	settledBefore := now.Add(-ItemRetention).UnixMilli()

	if err := s.inBatches(ctx, func() (bool, error) { return s.dropOldReceipts(ctx, receiptsBefore) }); err != nil {
		return fmt.Errorf("dropping old receipts: %w", err)
	}

	if err := s.inBatches(ctx, func() (bool, error) { return s.trimReceipts(ctx, ReceiptKeep) }); err != nil {
		return fmt.Errorf("trimming receipts: %w", err)
	}

	if err := s.inBatches(ctx, func() (bool, error) {
		ids, err := s.dispatchesWithOldItems(ctx, settledBefore)
		if err != nil || len(ids) == 0 {
			return false, err
		}

		return s.dropItems(ctx, ids, settledBefore)
	}); err != nil {
		return fmt.Errorf("dropping old transcript items: %w", err)
	}

	if err := s.dropMaskVersions(ctx, settledBefore); err != nil {
		return fmt.Errorf("dropping unused mask versions: %w", err)
	}

	return nil
}

// inBatches runs batch until one is not full, with a random pause between two.
func (s *Service) inBatches(ctx context.Context, batch func() (full bool, err error)) error {
	for {
		full, err := batch()
		if err != nil || !full {
			return err
		}

		pause := HousekeepPauseMin + time.Duration(s.random()*float64(HousekeepPauseMax-HousekeepPauseMin))

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
	}
}

func (s *Service) dropOldReceipts(ctx context.Context, before int64) (full bool, err error) {
	found, err := s.read().HasReceiptsBefore(ctx, before)
	if err != nil || found == 0 {
		return false, err
	}

	err = s.write(ctx, func(q *store.Queries, _ int64) error {
		n, err := q.DeleteReceiptsBefore(ctx, store.DeleteReceiptsBeforeParams{
			CreatedBefore: before, Lim: HousekeepReceipts,
		})
		full = n == HousekeepReceipts

		return err
	})

	return full, err
}

func (s *Service) trimReceipts(ctx context.Context, keep int64) (full bool, err error) {
	newest, err := s.read().NewestReceiptToTrim(ctx, keep)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}

	if err != nil {
		return false, err
	}

	err = s.write(ctx, func(q *store.Queries, _ int64) error {
		n, err := q.TrimReceipts(ctx, store.TrimReceiptsParams{
			CreatedAt: newest.CreatedAt, Caller: newest.Caller, RequestID: newest.RequestID, Lim: HousekeepReceipts,
		})
		full = n == HousekeepReceipts

		return err
	})

	return full, err
}

func (s *Service) dispatchesWithOldItems(ctx context.Context, settledBefore int64) ([]string, error) {
	return s.read().ListDispatchesWithOldItems(ctx, store.ListDispatchesWithOldItemsParams{
		SettledBefore: settledBefore, Lim: HousekeepDispatches,
	})
}

// dropItems removes up to HousekeepItems items of the Dispatches ids, and marks each one it leaves without any. The
// writer judges both again: an item may have come since ids were read.
func (s *Service) dropItems(ctx context.Context, ids []string, settledBefore int64) (full bool, err error) {
	err = s.write(ctx, func(q *store.Queries, now int64) error {
		room := int64(HousekeepItems)

		for _, id := range ids {
			n, err := q.DeleteOldDispatchItems(ctx, store.DeleteOldDispatchItemsParams{
				DispatchID: id, SettledBefore: settledBefore, Lim: room,
			})
			if err != nil {
				return fmt.Errorf("deleting the items of dispatch %s: %w", id, err)
			}

			if err := q.MarkDispatchItemsDropped(ctx, store.MarkDispatchItemsDroppedParams{
				Now: now, ID: id, SettledBefore: settledBefore,
			}); err != nil {
				return fmt.Errorf("marking dispatch %s: %w", id, err)
			}

			if room -= n; room == 0 {
				break
			}
		}

		full = room == 0 || len(ids) == HousekeepDispatches

		return nil
	})

	return full, err
}

func (s *Service) dropMaskVersions(ctx context.Context, settledBefore int64) error {
	if s.destroyUnusedMaskVersions == nil {
		return nil
	}

	found, err := s.read().HasUnusedMaskVersions(ctx, settledBefore)
	if err != nil || found == 0 {
		return err
	}

	return s.writeTx(ctx, func(tx *sql.Tx, _ *store.Queries, _ int64) error {
		return s.destroyUnusedMaskVersions(ctx, tx, settledBefore)
	})
}
