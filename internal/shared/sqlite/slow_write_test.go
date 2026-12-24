package sqlite_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"log/slog"
	"path/filepath"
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

// holdWriter takes the writer and gives it back slowThreshold after another transaction began to wait for it. It
// sends the time just before it did.
func holdWriter(t *testing.T, db *sql.DB) <-chan time.Time {
	t.Helper()

	holder, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)

	released := make(chan time.Time, 1)
	waiting := db.Stats().WaitCount

	go func() {
		assert.Eventually(t, func() bool { return db.Stats().WaitCount > waiting }, 5*time.Second, time.Millisecond)
		time.Sleep(slowThreshold)

		at := time.Now()

		assert.NoError(t, holder.Rollback())
		released <- at
	}()

	return released
}

type slowLine struct {
	Level     string `json:"level"`
	Event     string `json:"event"`
	Operation string `json:"operation"`
	HeldMS    int64  `json:"held_ms"`
	WaitedMS  int64  `json:"waited_ms"`
}

func slowLines(t *testing.T, out *bytes.Buffer) []slowLine {
	t.Helper()

	var lines []slowLine

	for dec := json.NewDecoder(out); dec.More(); {
		var line slowLine
		require.NoError(t, dec.Decode(&line))
		lines = append(lines, line)
	}

	return lines
}

func TestASlowWriteGivesOneLineWithItsNameAndDuration(t *testing.T) {
	t.Parallel()

	db, out := reported(t)
	released := holdWriter(t, db)

	asked := time.Now()
	holdFor(t, db, 2*slowThreshold)
	whole := time.Since(asked)
	<-released

	lines := slowLines(t, out)
	require.Len(t, lines, 1, "the deferred rollback after the commit adds no line")

	line := lines[0]
	assert.Equal(t, "WARN", line.Level)
	assert.Equal(t, "sqlite.slow_write", line.Event)
	assert.Equal(t, "shared/sqlite_test.holdFor", line.Operation)
	assert.GreaterOrEqual(t, line.HeldMS, (2 * slowThreshold).Milliseconds())
	assert.GreaterOrEqual(t, line.WaitedMS, slowThreshold.Milliseconds())
	assert.LessOrEqual(t, line.HeldMS+line.WaitedMS, whole.Milliseconds(), "no time counts as both waited and held")
}

func TestAnOrdinaryWriteGivesNoLineHoweverLongItWaited(t *testing.T) {
	t.Parallel()

	db, out := reported(t)
	released := holdWriter(t, db)
	holdFor(t, db, 0)
	// The write got the writer after its release, so it held it no longer than this.
	atMost := time.Since(<-released)

	// A slow machine may make the write itself slow; only then may there be a line, and never one with the wait in it.
	if atMost <= slowThreshold {
		assert.Empty(t, out.String())
	}

	for _, line := range slowLines(t, out) {
		assert.LessOrEqual(t, line.HeldMS, atMost.Milliseconds())
	}
}
