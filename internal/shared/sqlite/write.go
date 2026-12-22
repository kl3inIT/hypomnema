package sqlite

import (
	"context"
	"database/sql"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

// SlowWrite is how long a write transaction may hold the writer before it is logged, OpenClaw's
// DEFAULT_SLOW_TRANSACTION_HOLD_MS (src/infra/sqlite-transaction.ts).
const SlowWrite = time.Second

type slowReport struct {
	logger    *slog.Logger
	threshold time.Duration
}

// slowReports holds the slowReport of each *sql.DB that reports its slow writes.
var slowReports sync.Map

// ReportSlowWrites makes every transaction BeginWrite starts on db, and that holds the writer longer than
// threshold, one line in logger. DB.Close ends it.
func ReportSlowWrites(db *sql.DB, logger *slog.Logger, threshold time.Duration) {
	slowReports.Store(db, slowReport{logger: logger, threshold: threshold})
}

// WriteTx is a write transaction that is timed from when it got the writer to when it gave it back.
type WriteTx struct {
	*sql.Tx

	db     *sql.DB
	ctx    context.Context
	waited time.Duration
	began  time.Time
	ended  bool
}

// BeginWrite is db.BeginTx for a transaction that writes.
func BeginWrite(ctx context.Context, db *sql.DB) (*WriteTx, error) {
	asked := time.Now()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}

	began := time.Now()

	return &WriteTx{Tx: tx, db: db, ctx: ctx, waited: began.Sub(asked), began: began}, nil
}

// Commit commits the transaction.
func (t *WriteTx) Commit() error {
	err := t.Tx.Commit()
	t.end()

	return err
}

// Rollback rolls the transaction back; after Commit it does nothing but return sql.ErrTxDone.
func (t *WriteTx) Rollback() error {
	err := t.Tx.Rollback()
	t.end()

	return err
}

// end logs a slow transaction, once. The writer is already given back, so the logging holds nothing.
func (t *WriteTx) end() {
	if t.ended {
		return
	}

	t.ended = true
	held := time.Since(t.began)

	v, ok := slowReports.Load(t.db)
	if !ok {
		return
	}

	report, ok := v.(slowReport)
	if !ok || held <= report.threshold {
		return
	}

	report.logger.WarnContext(context.WithoutCancel(t.ctx), "a write transaction held the database long",
		slog.String("event", "sqlite.slow_write"), slog.String("operation", operationName()),
		slog.Int64("held_ms", held.Milliseconds()), slog.Int64("waited_ms", t.waited.Milliseconds()))
}

const module = "github.com/kl3inIT/hypomnema/internal/"

// writeHelpers are the names of the functions that only run another's transaction.
var writeHelpers = []string{"write", "writeTx", "Write", "WriteTx"}

// operationName is the function that asked for the transaction: the nearest caller that is neither this file's
// nor a write helper. It is a name from the code, never from data.
func operationName() string {
	pcs := make([]uintptr, 32)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(1, pcs)])

	for {
		frame, more := frames.Next()
		name := strings.TrimPrefix(frame.Function, module)

		if !strings.HasPrefix(name, "shared/sqlite.") &&
			!strings.HasPrefix(name, "controlplane/orchestration/internal/storeutil.") &&
			!slices.Contains(writeHelpers, name[strings.LastIndex(name, ".")+1:]) {
			return name
		}

		if !more {
			return "unknown"
		}
	}
}
