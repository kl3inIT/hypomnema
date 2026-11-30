package sqlite

// Scratch for issue #1512 Part 1 (never for main): a driver that wraps modernc's and writes each statement to
// the file HYP_QUERY_LOG names, with its time, rows and whether it ran for an HTTP request.

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	msqlite "modernc.org/sqlite"
)

// ScratchCounts and ScratchMicros are the request statements by name, since ScratchReset.
var (
	ScratchCounts = map[string]int{}
	ScratchMicros = map[string]int64{}
)

// ScratchReset empties them.
func ScratchReset() map[string]int {
	countLogMu.Lock()
	defer countLogMu.Unlock()
	out := ScratchCounts
	ScratchCounts, ScratchMicros = map[string]int{}, map[string]int64{}
	return out
}

// ScratchTake returns and empties them.
func ScratchTake() (map[string]int, map[string]int64) {
	countLogMu.Lock()
	defer countLogMu.Unlock()
	c, m := ScratchCounts, ScratchMicros
	ScratchCounts, ScratchMicros = map[string]int{}, map[string]int64{}
	return c, m
}

var (
	countLogMu sync.Mutex
	countLog   io.Writer
)

func init() {
	path := os.Getenv("HYP_QUERY_LOG")
	if path == "" {
		return
	}

	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		panic(err)
	}

	countLog = f

	sql.Register("sqlite-count", countDriver{})
}

func driverName() string {
	if countLog != nil {
		return "sqlite-count"
	}

	return "sqlite"
}

func logQuery(ctx context.Context, query string, start time.Time, rows int, err error) {
	tag := "bg"
	if ctx != nil && ctx.Value(http.ServerContextKey) != nil {
		tag = "req"
	}

	name := ""
	if strings.HasPrefix(query, "-- name: ") {
		name, _, _ = strings.Cut(strings.TrimPrefix(query, "-- name: "), " ")
	} else {
		name = strings.Join(strings.Fields(query), " ")
		if len(name) > 90 {
			name = name[:90]
		}
	}

	e := ""
	if err != nil && err != io.EOF {
		e = " ERR"
	}

	countLogMu.Lock()
	if tag == "req" {
		ScratchCounts[name]++
		ScratchMicros[name] += time.Since(start).Microseconds()
	}
	fmt.Fprintf(countLog, "%d\t%d\t%s\t%d\t%s%s\n", start.UnixNano(), time.Since(start).Microseconds(), tag, rows, name, e)
	countLogMu.Unlock()
}

type countDriver struct{}

func (countDriver) Open(name string) (driver.Conn, error) {
	c, err := (&msqlite.Driver{}).Open(name)
	if err != nil {
		return nil, err
	}

	return &countConn{Conn: c}, nil
}

type countConn struct{ driver.Conn }

func (c *countConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	start := time.Now()
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
	logQuery(ctx, "BEGIN", start, 0, err)

	return tx, err
}

func (c *countConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	s, err := c.Conn.(driver.ConnPrepareContext).PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}

	return &countStmt{Stmt: s, query: query}, nil
}

func (c *countConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	start := time.Now()
	r, err := c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
	logQuery(ctx, query, start, 0, err)

	return r, err
}

func (c *countConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	start := time.Now()
	r, err := c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
	if err != nil {
		logQuery(ctx, query, start, 0, err)

		return nil, err
	}

	return &countRows{Rows: r, ctx: ctx, query: query, start: start}, nil
}

func (c *countConn) ResetSession(ctx context.Context) error {
	if r, ok := c.Conn.(driver.SessionResetter); ok {
		return r.ResetSession(ctx)
	}

	return nil
}

func (c *countConn) IsValid() bool {
	if v, ok := c.Conn.(driver.Validator); ok {
		return v.IsValid()
	}

	return true
}

func (c *countConn) CheckNamedValue(v *driver.NamedValue) error {
	if ch, ok := c.Conn.(driver.NamedValueChecker); ok {
		return ch.CheckNamedValue(v)
	}

	return driver.ErrSkip
}

type countStmt struct {
	driver.Stmt
	query string
}

func (s *countStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	start := time.Now()
	r, err := s.Stmt.(driver.StmtExecContext).ExecContext(ctx, args)
	logQuery(ctx, s.query, start, 0, err)

	return r, err
}

func (s *countStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	start := time.Now()
	r, err := s.Stmt.(driver.StmtQueryContext).QueryContext(ctx, args)
	if err != nil {
		logQuery(ctx, s.query, start, 0, err)

		return nil, err
	}

	return &countRows{Rows: r, ctx: ctx, query: s.query, start: start}, nil
}

type countRows struct {
	driver.Rows
	ctx   context.Context
	query string
	start time.Time
	n     int
}

func (r *countRows) Next(dest []driver.Value) error {
	err := r.Rows.Next(dest)
	if err == nil {
		r.n++
	}

	return err
}

func (r *countRows) Close() error {
	err := r.Rows.Close()
	logQuery(r.ctx, r.query, r.start, r.n, nil)

	return err
}

func (r *countRows) ColumnTypeDatabaseTypeName(i int) string {
	if c, ok := r.Rows.(driver.RowsColumnTypeDatabaseTypeName); ok {
		return c.ColumnTypeDatabaseTypeName(i)
	}

	return ""
}
