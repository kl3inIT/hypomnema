package orchestration

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario: issue #3006. The suggestions kept before the other buttons came keep their words and get their number in
// each meeting, in the order they were asked, also those of one millisecond. A question is kept only with its words,
// and a picture only with Assist or a question. The way back keeps the suggestions and drops the rest.
func TestMigrationNumbersTheAnswersOfAMeeting(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	own := migrationVersion(t, "_meeting_answer_actions.sql")
	before := versionBefore(t, own)
	db, p := databaseAt(t, before)

	run := func(stmts ...string) {
		t.Helper()

		for _, stmt := range stmts {
			_, err := db.ExecContext(ctx, stmt)
			require.NoError(t, err, stmt)
		}
	}
	list := func(query string) []string {
		t.Helper()

		rows, err := db.QueryContext(ctx, query)
		require.NoError(t, err)

		defer func() { _ = rows.Close() }()

		var out []string

		for rows.Next() {
			var s string
			require.NoError(t, rows.Scan(&s))
			out = append(out, s)
		}

		require.NoError(t, rows.Err())

		return out
	}

	run(`INSERT INTO meetings (id, title, titled, file_name, media_type, size, state, created_at, updated_at)
		 VALUES ('m1', 'A', 1, '', '', 1, 'transcribed', 1, 1), ('m2', 'B', 1, '', '', 1, 'transcribed', 1, 1)`,
		`INSERT INTO meeting_answers (id, meeting_id, action, digest, through, model, state, text, created_at)
		 VALUES ('b', 'm1', 'what_should_i_say', 'd', 1, 'm', 'done', 'first', 5),
		        ('a', 'm1', 'what_should_i_say', 'd', 2, 'm', 'done', 'second', 5),
		        ('c', 'm2', 'what_should_i_say', 'd', 3, 'm', 'failed', '', 4),
		        ('d', 'm1', 'what_should_i_say', 'd', 4, 'm', 'done', 'third', 6)`)

	_, err := p.UpTo(ctx, own)
	require.NoError(t, err)

	assert.Equal(t, []string{"m1 1 first 1", "m1 2 second 2", "m1 3 third 4", "m2 1  3"},
		list(`SELECT meeting_id || ' ' || n || ' ' || text || ' ' || through FROM meeting_answers ORDER BY meeting_id, n`))

	const insert = `INSERT INTO meeting_answers (id, meeting_id, n, action, question, picture, digest, through, model,
		state, created_at) VALUES `

	for _, values := range []string{
		`('x', 'm1', 3, 'recap', '', 0, '', 0, 'm', 'done', 7)`,
		`('x', 'm1', 9, 'question', '', 0, '', 0, 'm', 'done', 7)`,
		`('x', 'm1', 9, 'recap', 'Why?', 0, '', 0, 'm', 'done', 7)`,
		`('x', 'm1', 9, 'recap', '', 1, '', 0, 'm', 'done', 7)`,
		`('x', 'm1', 9, 'sources', '', 0, '', 0, 'm', 'done', 7)`,
	} {
		_, err := db.ExecContext(ctx, insert+values)
		require.Error(t, err, values)
	}

	run(insert + `('q', 'm1', 4, 'question', 'Why?', 1, '', 0, 'm', 'done', 7)`)

	_, err = p.DownTo(ctx, before)
	require.NoError(t, err)
	assert.Equal(t, []string{"b", "a", "d", "c"},
		list(`SELECT id FROM meeting_answers ORDER BY meeting_id, created_at, rowid`))
}
