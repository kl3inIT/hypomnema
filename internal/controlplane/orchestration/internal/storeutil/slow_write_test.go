package storeutil_test

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/storeutil"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
)

type service struct {
	db *sql.DB
}

func (s service) write(ctx context.Context) error {
	return storeutil.Write(ctx, s.db, platform.SystemClock{}, func() {},
		func(*store.Queries, int64) error { return nil })
}

func finishSomething(ctx context.Context, s service) error { return s.write(ctx) }

// A store's write helpers are passed over: the line names the operation that asked for the write.
func TestASlowStoreWriteIsNamedByWhatAskedForIt(t *testing.T) {
	t.Parallel()

	db, err := sqlite.Open(t.Context(), sqlite.Config{Path: filepath.Join(t.TempDir(), "db", "t.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	var out bytes.Buffer
	sqlite.ReportSlowWrites(db, slog.New(slog.NewJSONHandler(&out, nil)), 0)

	require.NoError(t, finishSomething(t.Context(), service{db: db}))

	assert.Contains(t, out.String(), `"operation":"controlplane/orchestration/internal/storeutil_test.finishSomething"`)
}
