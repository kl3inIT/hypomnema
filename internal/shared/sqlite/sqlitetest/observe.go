package sqlitetest

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"

	moderncsqlite "modernc.org/sqlite"

	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
)

// OpenObserved opens a test database like Open does and invokes onQuery before every SQL query executes.
// It is intended for tests that assert a query is skipped on a hot path.
func OpenObserved(ctx context.Context, cfg sqlite.Config, onQuery func(query string)) (*sql.DB, error) {
	return openObserved(ctx, cfg, &observeConnector{onQuery: onQuery})
}

// OpenObservedRows is OpenObserved with the hook after a query instead: onClose runs when the query's rows are closed,
// so what the caller read is decided. It is intended for tests that hold callers there until all have read.
func OpenObservedRows(ctx context.Context, cfg sqlite.Config, onClose func(query string)) (*sql.DB, error) {
	return openObserved(ctx, cfg, &observeConnector{onClose: onClose})
}

func openObserved(ctx context.Context, cfg sqlite.Config, connector *observeConnector) (*sql.DB, error) {
	if !filepath.IsAbs(cfg.Path) {
		return nil, fmt.Errorf("database path %q must be absolute", cfg.Path)
	}

	q := url.Values{}
	q.Set("_txlock", "immediate")

	for _, p := range []string{
		"busy_timeout=5000",
		"foreign_keys=ON",
		"journal_mode=WAL",
		"synchronous=OFF",
		"temp_store=MEMORY",
		"trusted_schema=OFF",
	} {
		q.Add("_pragma", p)
	}

	slashPath := filepath.ToSlash(cfg.Path)
	if runtime.GOOS == "windows" && len(slashPath) >= 2 && slashPath[1] == ':' {
		slashPath = "/" + slashPath
	}

	dsn := (&url.URL{Scheme: "file", Path: slashPath, RawQuery: q.Encode()}).String()

	connector.inner, connector.dsn = &moderncsqlite.Driver{}, dsn
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if err := db.PingContext(ctx); err != nil {
		return nil, errors.Join(err, db.Close())
	}

	return db, nil
}

type observeConnector struct {
	inner   driver.Driver
	dsn     string
	onQuery func(string)
	onClose func(string)
}

func (c *observeConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.inner.Open(c.dsn)
	if err != nil {
		return nil, err
	}

	return &observeConn{inner: conn, onQuery: c.onQuery, onClose: c.onClose}, nil
}

func (c *observeConnector) Driver() driver.Driver { return c.inner }

type observeConn struct {
	inner   driver.Conn
	onQuery func(string)
	onClose func(string)
}

var (
	_ driver.Conn               = (*observeConn)(nil)
	_ driver.ConnPrepareContext = (*observeConn)(nil)
	_ driver.ConnBeginTx        = (*observeConn)(nil)
	_ driver.QueryerContext     = (*observeConn)(nil)
	_ driver.ExecerContext      = (*observeConn)(nil)
	_ driver.Pinger             = (*observeConn)(nil)
	_ driver.NamedValueChecker  = (*observeConn)(nil)
)

func (c *observeConn) Prepare(query string) (driver.Stmt, error) {
	s, err := c.inner.Prepare(query)
	if err != nil {
		return nil, err
	}

	return &observeStmt{inner: s, query: query, onQuery: c.onQuery}, nil
}

func (c *observeConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	var (
		s   driver.Stmt
		err error
	)

	if pc, ok := c.inner.(driver.ConnPrepareContext); ok {
		s, err = pc.PrepareContext(ctx, query)
	} else {
		s, err = c.inner.Prepare(query)
	}

	if err != nil {
		return nil, err
	}

	return &observeStmt{inner: s, query: query, onQuery: c.onQuery}, nil
}

func (c *observeConn) Close() error { return c.inner.Close() }

//nolint:staticcheck // driver.Conn requires Begin alongside BeginTx.
func (c *observeConn) Begin() (driver.Tx, error) { return c.inner.Begin() }

func (c *observeConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if bt, ok := c.inner.(driver.ConnBeginTx); ok {
		return bt.BeginTx(ctx, opts)
	}

	return c.inner.Begin() //nolint:staticcheck // fallback when inner does not implement ConnBeginTx
}

func (c *observeConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if c.onQuery != nil {
		c.onQuery(query)
	}

	qc, ok := c.inner.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}

	rows, err := qc.QueryContext(ctx, query, args)
	if err != nil || c.onClose == nil {
		return rows, err
	}

	return &observeRows{Rows: rows, closed: func() { c.onClose(query) }}, nil
}

type observeRows struct {
	driver.Rows

	closed func()
}

func (r *observeRows) Close() error {
	err := r.Rows.Close()
	r.closed()

	return err
}

func (c *observeConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	ec, ok := c.inner.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}

	if c.onQuery != nil {
		c.onQuery(query)
	}

	return ec.ExecContext(ctx, query, args)
}

func (c *observeConn) Ping(ctx context.Context) error {
	if p, ok := c.inner.(driver.Pinger); ok {
		return p.Ping(ctx)
	}

	return nil
}

func (c *observeConn) CheckNamedValue(nv *driver.NamedValue) error {
	if nvc, ok := c.inner.(driver.NamedValueChecker); ok {
		return nvc.CheckNamedValue(nv)
	}

	return driver.ErrSkip
}

type observeStmt struct {
	inner   driver.Stmt
	query   string
	onQuery func(string)
}

var (
	_ driver.Stmt             = (*observeStmt)(nil)
	_ driver.StmtQueryContext = (*observeStmt)(nil)
	_ driver.StmtExecContext  = (*observeStmt)(nil)
)

func (s *observeStmt) Close() error  { return s.inner.Close() }
func (s *observeStmt) NumInput() int { return s.inner.NumInput() }

//nolint:staticcheck // driver.Stmt requires Exec alongside ExecContext.
func (s *observeStmt) Exec(args []driver.Value) (driver.Result, error) { return s.inner.Exec(args) }

//nolint:staticcheck // driver.Stmt requires Query alongside QueryContext.
func (s *observeStmt) Query(args []driver.Value) (driver.Rows, error) {
	if s.onQuery != nil {
		s.onQuery(s.query)
	}

	return s.inner.Query(args)
}

func (s *observeStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	if s.onQuery != nil {
		s.onQuery(s.query)
	}

	if ec, ok := s.inner.(driver.StmtExecContext); ok {
		return ec.ExecContext(ctx, args)
	}

	return nil, driver.ErrSkip
}

func (s *observeStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	if s.onQuery != nil {
		s.onQuery(s.query)
	}

	if qc, ok := s.inner.(driver.StmtQueryContext); ok {
		return qc.QueryContext(ctx, args)
	}

	return nil, driver.ErrSkip
}

// IsQuery reports whether query contains the named sqlc query marker.
func IsQuery(query, name string) bool {
	return strings.Contains(query, "-- name: "+name+" ")
}
