package modelgateway_test

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

const oldRequests = 1000

// purgeable is a gateway with a key, revoked, whose oldRequests requests are all past the time they are kept, and
// 450 more revoked keys that sent nothing. onDelete, once armed, runs before each delete of old requests.
func purgeable(t *testing.T, onDelete *func()) (*modelgateway.Service, *sql.DB) {
	t.Helper()

	path := sqlitetest.Migrated(t, orchestration.Migrate)
	db, err := sqlitetest.OpenObserved(t.Context(), sqlite.Config{Path: path}, func(query string) {
		if *onDelete != nil && strings.Contains(query, "DELETE FROM gateway_usage") {
			(*onDelete)()
		}
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	g := modelgateway.New(db, fixedClock{}, platform.NewID, nil, nil).WithKeyVault(testKeyVault(t, db))

	var busy modelgateway.Key
	for i := range 451 {
		key, _, err := g.AddKey(t.Context(), fmt.Sprintf("key-%d", i), nil, nil)
		require.NoError(t, err)
		require.NoError(t, g.RevokeKey(t.Context(), key.ID))

		if i == 0 {
			busy = key
		}
	}

	at := fixedClock{}.Now().Add(-40 * 24 * time.Hour)
	for range oldRequests {
		request(t, db, platform.NewID("req"), busy.ID, at)
	}

	return g, db
}

func requestsLeft(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
},
) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, "SELECT count(*) FROM gateway_usage").Scan(&n)

	return n, err
}

// Scenario (issue #2902): another writer that asks for the database while a large purge runs gets it before the
// purge has deleted everything.
func TestAnotherWriterGetsThroughWhileALargePurgeRuns(t *testing.T) {
	t.Parallel()

	var onDelete func()

	g, db := purgeable(t, &onDelete)

	type seen struct {
		left int
		err  error
	}

	other := make(chan seen, 1)
	onDelete = func() {
		onDelete = nil
		waiting := db.Stats().WaitCount

		go func() {
			tx, err := db.BeginTx(t.Context(), nil)
			if err != nil {
				other <- seen{err: err}
				return
			}

			left, err := requestsLeft(t.Context(), tx)
			other <- seen{left: left, err: err}
			_ = tx.Rollback()
		}()

		for deadline := time.Now().Add(5 * time.Second); db.Stats().WaitCount == waiting && time.Now().Before(deadline); {
			time.Sleep(time.Millisecond)
		}
	}

	purged, err := g.Purge(t.Context())
	require.NoError(t, err)
	assert.Equal(t, modelgateway.Purged{Requests: oldRequests, Keys: 451}, purged)

	require.Nil(t, onDelete, "the purge deleted no requests through the hook")

	got := <-other
	require.NoError(t, got.err)
	assert.Positive(t, got.left, "the other writer waited for the whole purge")
}

// Scenario (issue #2902): a purge cut off half way keeps what it deleted, and the next one deletes the rest.
func TestAPurgeCutOffHalfWayIsFinishedByTheNext(t *testing.T) {
	t.Parallel()

	var onDelete func()

	g, db := purgeable(t, &onDelete)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	deletes := 0
	onDelete = func() {
		if deletes++; deletes == 3 {
			cancel()
		}
	}

	first, err := g.Purge(ctx)
	require.Error(t, err)

	onDelete = nil

	left, err := requestsLeft(t.Context(), db)
	require.NoError(t, err)
	assert.Positive(t, left)
	assert.Less(t, left, oldRequests)
	assert.EqualValues(t, oldRequests-left, first.Requests, "what was committed is counted")

	second, err := g.Purge(t.Context())
	require.NoError(t, err)
	assert.EqualValues(t, left, second.Requests)
	assert.EqualValues(t, 451, second.Keys)

	left, err = requestsLeft(t.Context(), db)
	require.NoError(t, err)
	assert.Zero(t, left)
}
