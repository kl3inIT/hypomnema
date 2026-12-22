package sqlite_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
)

const slowThreshold = 100 * time.Millisecond

func reported(t *testing.T) (*sql.DB, *bytes.Buffer) {
	t.Helper()

	db, err := sqlite.Open(t.Context(), sqlite.Config{Path: filepath.Join(t.TempDir(), "db", "t.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	var out bytes.Buffer
	sqlite.ReportSlowWrites(db, slog.New(slog.NewJSONHandler(&out, nil)), slowThreshold)

	return db, &out
}

func holdFor(t *testing.T, db *sql.DB, d time.Duration) {
	t.Helper()

	tx, err := sqlite.BeginWrite(t.Context(), db)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()

	time.Sleep(d)
	require.NoError(t, tx.Commit())
}

func TestASlowWriteGivesOneLineWithItsNameAndDuration(t *testing.T) {
	t.Parallel()

	db, out := reported(t)
	holdFor(t, db, 2*slowThreshold)

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	require.Len(t, lines, 1, "the deferred rollback after the commit adds no line")

	var line struct {
		Level     string `json:"level"`
		Event     string `json:"event"`
		Operation string `json:"operation"`
		HeldMS    int64  `json:"held_ms"`
		WaitedMS  int64  `json:"waited_ms"`
	}
	require.NoError(t, json.Unmarshal([]byte(lines[0]), &line))
	assert.Equal(t, "WARN", line.Level)
	assert.Equal(t, "sqlite.slow_write", line.Event)
	assert.Equal(t, "shared/sqlite_test.holdFor", line.Operation)
	assert.GreaterOrEqual(t, line.HeldMS, (2 * slowThreshold).Milliseconds())
	assert.Less(t, line.WaitedMS, slowThreshold.Milliseconds())
}

func TestAnOrdinaryWriteGivesNoLineHoweverLongItWaited(t *testing.T) {
	t.Parallel()

	db, out := reported(t)
	holdFor(t, db, 0)

	holder, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)

	done := make(chan struct{})
	waiting := db.Stats().WaitCount

	go func() {
		defer close(done)

		tx, err := sqlite.BeginWrite(t.Context(), db)
		if assert.NoError(t, err) {
			assert.NoError(t, tx.Commit())
		}
	}()

	require.Eventually(t, func() bool { return db.Stats().WaitCount > waiting }, 5*time.Second, time.Millisecond)
	time.Sleep(2 * slowThreshold)
	require.NoError(t, holder.Rollback())
	<-done

	assert.Empty(t, out.String())
}
