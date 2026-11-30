package controlplane

// Scratch for issue #1512 Part 1.2 (never for main): EXPLAIN QUERY PLAN of every sqlc query, on modernc, with the
// migrated schema. Run with EQP1512=<out.tsv>.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

func TestEQP1512(t *testing.T) {
	out := os.Getenv("EQP1512")
	if out == "" {
		t.Skip("EQP1512=<file>")
	}

	ctx := t.Context()
	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	var version string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&version))

	files, err := filepath.Glob("../../internal/controlplane/*/internal/store/*.sql.go")
	require.NoError(t, err)

	slice := regexp.MustCompile(`/\*SLICE:\w+\*/\?`)
	numbered := regexp.MustCompile(`\?\d+`)
	f, err := os.Create(out)
	require.NoError(t, err)
	defer f.Close()
	fmt.Fprintf(f, "# sqlite %s (modernc)\n", version)

	n := 0
	for _, file := range files {
		fset := token.NewFileSet()
		af, err := parser.ParseFile(fset, file, nil, 0)
		require.NoError(t, err)
		for _, d := range af.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, spec := range gd.Specs {
				vs := spec.(*ast.ValueSpec)
				if len(vs.Values) != 1 {
					continue
				}
				lit, ok := vs.Values[0].(*ast.BasicLit)
				if !ok {
					continue
				}
				q, err := strconv.Unquote(lit.Value)
				if err != nil || !strings.HasPrefix(q, "-- name: ") {
					continue
				}
				name, _, _ := strings.Cut(strings.TrimPrefix(q, "-- name: "), " ")
				q = slice.ReplaceAllString(q, "?")
				q = numbered.ReplaceAllString(q, "?")
				args := make([]any, strings.Count(q, "?"))
				rows, err := db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+q, args...)
				pkg := strings.Split(file, "/")[4]
				if err != nil {
					fmt.Fprintf(f, "%s\t%s\tERR\t%v\n", pkg, name, err)
					continue
				}
				var plan []string
				for rows.Next() {
					var id, parent, notused int
					var detail string
					require.NoError(t, rows.Scan(&id, &parent, &notused, &detail))
					plan = append(plan, detail)
				}
				require.NoError(t, rows.Err())
				_ = rows.Close()
				fmt.Fprintf(f, "%s\t%s\t%s\t%s\n", pkg, name, strings.Join(plan, " | "), strings.Join(strings.Fields(q), " "))
				n++
			}
		}
	}
	t.Logf("%d queries, sqlite %s", n, version)
}
