package orchestration

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario: issue #3006, item 5. The meetings kept before leave nothing out, and one deleted takes its passages out of
// the index with it. The way back keeps the meetings, whose lines are then written as before.
func TestMigrationKeepsThePassagesOfAnswerSources(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	own := migrationVersion(t, "_answer_sources.sql")
	before := versionBefore(t, own)
	db, p := databaseAt(t, before)

	run := func(stmts ...string) {
		t.Helper()

		for _, stmt := range stmts {
			_, err := db.ExecContext(ctx, stmt)
			require.NoError(t, err, stmt)
		}
	}
	read := func(query string) string {
		t.Helper()

		var s string
		require.NoError(t, db.QueryRowContext(ctx, query).Scan(&s))

		return s
	}

	run(`INSERT INTO meetings (id, title, titled, file_name, media_type, size, state, created_at, updated_at)
		 VALUES ('m1', 'A', 1, '', '', 1, 'transcribed', 1, 1), ('m2', 'B', 1, '', '', 1, 'transcribed', 1, 1)`)

	_, err := p.UpTo(ctx, own)
	require.NoError(t, err)
	assert.Equal(t, "{}", read(`SELECT left_out FROM meetings WHERE id = 'm1'`))

	const found = `SELECT count(*) FROM answer_passages_fts WHERE answer_passages_fts = 'budget'`

	run(`INSERT INTO answer_passages (meeting_id, text) VALUES ('m1', 'the budget'), ('m2', 'a budget')`)
	assert.Equal(t, "2", read(found))
	run(`DELETE FROM meetings WHERE id = 'm1'`)
	assert.Equal(t, "1", read(found))
	run(`INSERT INTO answer_passages_fts (answer_passages_fts, rank) VALUES ('integrity-check', 1)`)

	_, err = p.DownTo(ctx, before)
	require.NoError(t, err)
	run(`INSERT INTO meeting_speakers (meeting_id, track, label, position) VALUES ('m2', 'mic', '1', 1)`,
		`UPDATE meeting_speakers SET name = 'Mai' WHERE meeting_id = 'm2'`, `DELETE FROM meetings WHERE id = 'm2'`)
	assert.Equal(t, "0", read(`SELECT count(*) FROM meetings`))
}
