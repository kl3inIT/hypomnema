package orchestration

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// Scenarios (issue #2892): the minute's sweep judged a Run of 209 pull requests inside a write transaction, with a
// read of the Run's events for each, and the pins and limit readings that waited for the one writer passed their
// one-second deadline.

// countingDB counts the queries the store runs.
type countingDB struct {
	*sql.DB
	queries int
}

func (c *countingDB) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	c.queries++

	return c.DB.QueryContext(ctx, query, args...)
}

func (c *countingDB) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	c.queries++

	return c.DB.QueryRowContext(ctx, query, args...)
}

func TestTheSweepLeavesTheWriterAloneForARunThatIsNotSettled(t *testing.T) {
	t.Parallel()

	pool, err := sqlite.OpenDB(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = pool.Close() })

	s := New(pool.WriteDB(), &fakeClock{now: t0}, platform.NewID, WithReadDB(pool.ReadDB()))
	run, err := s.CreateRun(t.Context(), NewRun{Objective: "still at work", CreatedBy: "owner"})
	require.NoError(t, err)
	_, err = s.CreateTasks(t.Context(), run.ID, []NewTask{{Ref: "t", Profile: "implementer", Spec: "work"}})
	require.NoError(t, err)

	tx, err := pool.WriteDB().BeginTx(t.Context(), nil)
	require.NoError(t, err)

	defer func() { _ = tx.Rollback() }()

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	done, err := s.FinishSettledRuns(ctx, readNothing)
	require.NoError(t, err, "the sweep waited for the writer")
	assert.Empty(t, done)
}

func TestJudgingARunTakesTheSameQueriesHoweverManyPullRequestsItHas(t *testing.T) {
	t.Parallel()

	judge := func(requests int) int {
		w := newWorld(t)
		p := newPRRun(t, w)
		ctx := t.Context()
		d, err := w.s.LatestDispatch(ctx, p.task.ID)
		require.NoError(t, err)

		for i := range requests {
			url := fmt.Sprintf("https://github.com/kl3inIT/Hypomnema/pull/%d", 5000+i)
			_, err := w.db.ExecContext(ctx, "INSERT INTO pull_request_lookups (dispatch_id, url, since) VALUES (?, ?, 1)",
				d.ID, url)
			require.NoError(t, err)
			_, err = w.db.ExecContext(ctx, `INSERT INTO events (kind, run_id, task_id, dispatch_id, payload, created_at)
				VALUES ('escalation', ?, ?, ?,
				        json_object('kind', 'pull_request', 'pull_request', lower(?), 'state', 'merged'), 1)`,
				w.run.ID, p.task.ID, d.ID, url)
			require.NoError(t, err)
		}

		run, err := store.New(w.db).GetRun(ctx, w.run.ID)
		require.NoError(t, err)

		db := &countingDB{DB: w.db}
		_, err = requestsEnded(ctx, store.New(db), w.clock.now.UnixMilli(), run, nil)
		require.NoError(t, err)

		return db.queries
	}

	assert.Equal(t, judge(2), judge(40))
}

func TestUnsettledLookupsReadTheEventsOfARunOnce(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openMigrated(t)
	rec := &queryRecorder{DB: db}
	_, err := store.New(rec).ListUnsettledPullRequestLookups(ctx, math.MaxInt64)
	require.NoError(t, err)

	plan := queryPlan(ctx, t, db, rec.query, rec.args...)
	assert.NotContains(t, plan, "CORRELATED", plan)
	assert.Contains(t, plan, "USING INDEX events_run", plan)
	assert.NotContains(t, plan, "SCAN e", plan)
}
