package videogen

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/videogen/internal/store"
)

// MaxList bounds a page of List.
const MaxList = 500

// Cursor is where a page of List goes on from: the last job's creation time and id.
type Cursor struct {
	CreatedAt time.Time
	ID        string
}

// List is a page of every job, whoever asked for it and in whatever state, in the Studio's order (issue #2474, row
// 7): the newest first, then by id. A page goes on after the cursor (nil: from the newest), so a job asked for
// between two pages is not read again; limit is at least 1 and at most MaxList.
func (s *Service) List(ctx context.Context, after *Cursor, limit int) ([]Job, error) {
	arg := store.ListGenerationsParams{BeforeAt: math.MaxInt64, RowLimit: int64(min(max(limit, 1), MaxList))}
	if after != nil {
		arg.BeforeAt, arg.AfterID = after.CreatedAt.UnixMilli(), after.ID
	}

	rows, err := store.New(s.db).ListGenerations(ctx, arg)
	if err != nil {
		return nil, fmt.Errorf("listing the generated videos: %w", err)
	}

	out := make([]Job, 0, len(rows))
	for _, r := range rows {
		out = append(out, jobOf(r))
	}

	return out, nil
}
