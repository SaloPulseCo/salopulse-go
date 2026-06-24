// Package-level database/sql instrumentation helpers.
//
// This file provides an optional, dependency-light way to capture SQL queries
// from database/sql by wrapping a driver.Driver. Register a wrapped driver and
// open your *sql.DB through it; every query/exec is timed and forwarded to
// CaptureSQL using the connection's context (so request-scope N+1 detection
// applies when the context carries a request scope from Middleware).
package salopulse

import (
	"context"
	"database/sql/driver"
	"time"
)

// WrapDriver wraps an existing driver.Driver so that all queries and execs are
// captured. dialect (e.g. "postgres") is recorded globally via
// SetDatabaseDialect. Typical usage:
//
//	sql.Register("salopulse-postgres", salopulse.WrapDriver(&pq.Driver{}, "postgres"))
//	db, _ := sql.Open("salopulse-postgres", dsn)
//
// Pass query contexts (db.QueryContext/ExecContext with the request's context)
// to enable request-scope correlation and N+1 detection.
func WrapDriver(d driver.Driver, dialect string) driver.Driver {
	if dialect != "" {
		SetDatabaseDialect(dialect)
	}
	return &wrappedDriver{wrapped: d}
}

type wrappedDriver struct{ wrapped driver.Driver }

func (d *wrappedDriver) Open(name string) (driver.Conn, error) {
	c, err := d.wrapped.Open(name)
	if err != nil {
		return nil, err
	}
	return &wrappedConn{wrapped: c}, nil
}

type wrappedConn struct{ wrapped driver.Conn }

func (c *wrappedConn) Prepare(query string) (driver.Stmt, error) {
	s, err := c.wrapped.Prepare(query)
	if err != nil {
		return nil, err
	}
	return &wrappedStmt{wrapped: s, query: query}, nil
}

func (c *wrappedConn) Close() error              { return c.wrapped.Close() }
func (c *wrappedConn) Begin() (driver.Tx, error) { return c.wrapped.Begin() }

// ExecContext captures Exec statements when the underlying conn supports it.
func (c *wrappedConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	execer, ok := c.wrapped.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	start := time.Now()
	res, err := execer.ExecContext(ctx, query, args)
	rows := int64(-1)
	if err == nil && res != nil {
		if n, e := res.RowsAffected(); e == nil {
			rows = n
		}
	}
	captureFromHook(ctx, query, start, rows)
	return res, err
}

// QueryContext captures Query statements when the underlying conn supports it.
func (c *wrappedConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	queryer, ok := c.wrapped.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	start := time.Now()
	rows, err := queryer.QueryContext(ctx, query, args)
	captureFromHook(ctx, query, start, -1)
	return rows, err
}

type wrappedStmt struct {
	wrapped driver.Stmt
	query   string
}

func (s *wrappedStmt) Close() error  { return s.wrapped.Close() }
func (s *wrappedStmt) NumInput() int { return s.wrapped.NumInput() }

func (s *wrappedStmt) Exec(args []driver.Value) (driver.Result, error) {
	start := time.Now()
	res, err := s.wrapped.Exec(args) //nolint:staticcheck // legacy path
	rows := int64(-1)
	if err == nil && res != nil {
		if n, e := res.RowsAffected(); e == nil {
			rows = n
		}
	}
	captureFromHook(context.Background(), s.query, start, rows)
	return res, err
}

func (s *wrappedStmt) Query(args []driver.Value) (driver.Rows, error) {
	start := time.Now()
	rows, err := s.wrapped.Query(args) //nolint:staticcheck // legacy path
	captureFromHook(context.Background(), s.query, start, -1)
	return rows, err
}

// captureFromHook forwards a captured query to the default client.
func captureFromHook(ctx context.Context, query string, start time.Time, rows int64) {
	durationMs := int(time.Since(start).Milliseconds())
	rowsReturned := -1
	if rows >= 0 {
		rowsReturned = int(rows)
	}
	client().CaptureSQL(ctx, query, durationMs, rowsReturned)
}

// ensure interface assertions (compile-time documentation of capabilities).
var (
	_ driver.Driver         = (*wrappedDriver)(nil)
	_ driver.Conn           = (*wrappedConn)(nil)
	_ driver.ExecerContext  = (*wrappedConn)(nil)
	_ driver.QueryerContext = (*wrappedConn)(nil)
	_ driver.Stmt           = (*wrappedStmt)(nil)
)
