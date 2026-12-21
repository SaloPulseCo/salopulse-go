package salopulse

import (
	"context"
	"database/sql/driver"
	"errors"
	"io"
	"time"
)

// WrapDriver returns a driver that records every query run through it.
// dialect ("postgres", "mysql", "sqlite", "mssql") is reported with the
// queries of this driver and selects how their literal values are removed.
//
// The wrapper offers database/sql every optional driver feature and passes
// each one on to the real driver; where the real driver lacks a feature the
// wrapper answers exactly as database/sql would have without it. Wrapping a
// driver therefore changes nothing about how the application's queries,
// transactions and connection checks behave.
//
// Code that reaches for the driver's own connection type through
// (*sql.Conn).Raw receives the wrapper; call its Unwrap() driver.Conn method
// to get the real connection.
func WrapDriver(d driver.Driver, dialect string) driver.Driver {
	dialect = registerDialect(dialect)
	return &wrappedDriver{wrapped: d, dialect: dialect}
}

// WrapConnector does the same for a driver.Connector, for use with
// sql.OpenDB.
func WrapConnector(c driver.Connector, dialect string) driver.Connector {
	dialect = registerDialect(dialect)
	return &wrappedConnector{wrapped: c, drv: &wrappedDriver{wrapped: c.Driver(), dialect: dialect}}
}

// registerDialect normalizes the dialect and, when no default was chosen
// yet, makes it the default for queries captured by hand with CaptureSQL.
func registerDialect(dialect string) string {
	if dialect == "" {
		return ""
	}
	dialect = normalizeDialect(dialect)
	if v, _ := dialectOverride.Load().(string); v == "" {
		dialectOverride.Store(dialect)
	}
	return dialect
}

type wrappedDriver struct {
	wrapped driver.Driver
	dialect string
}

func (d *wrappedDriver) Open(name string) (driver.Conn, error) {
	c, err := d.wrapped.Open(name)
	if err != nil {
		return nil, err
	}
	return wrapConn(c, d.dialect), nil
}

func (d *wrappedDriver) OpenConnector(name string) (driver.Connector, error) {
	if dc, ok := d.wrapped.(driver.DriverContext); ok {
		c, err := dc.OpenConnector(name)
		if err != nil {
			return nil, err
		}
		return &wrappedConnector{wrapped: c, drv: d}, nil
	}
	return &wrappedConnector{wrapped: dsnConnector{dsn: name, driver: d.wrapped}, drv: d}, nil
}

// dsnConnector is what database/sql itself uses for drivers that do not
// provide connectors.
type dsnConnector struct {
	dsn    string
	driver driver.Driver
}

func (c dsnConnector) Connect(context.Context) (driver.Conn, error) { return c.driver.Open(c.dsn) }
func (c dsnConnector) Driver() driver.Driver                        { return c.driver }

type wrappedConnector struct {
	wrapped driver.Connector
	drv     *wrappedDriver
}

func (c *wrappedConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.wrapped.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return wrapConn(conn, c.drv.dialect), nil
}

func (c *wrappedConnector) Driver() driver.Driver { return c.drv }

func (c *wrappedConnector) Close() error {
	if closer, ok := c.wrapped.(io.Closer); ok {
		return closer.Close()
	}
	return nil
}

type wrappedConn struct {
	wrapped driver.Conn
	dialect string
}

// database/sql converts the arguments of a direct Exec or Query with the
// connection's rules before it knows whether the driver will run the
// statement, and only does so for connections that can run statements
// directly. A wrapper that always claimed that ability would have arguments
// rejected that the driver's prepared statements accept. So the wrapper shows
// ExecContext and QueryContext only when the real connection has them.

type execConn struct{ *wrappedConn }

func (c execConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	return c.execContext(ctx, query, args)
}

type queryConn struct{ *wrappedConn }

func (c queryConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	return c.queryContext(ctx, query, args)
}

type execQueryConn struct{ *wrappedConn }

func (c execQueryConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	return c.execContext(ctx, query, args)
}

func (c execQueryConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	return c.queryContext(ctx, query, args)
}

func wrapConn(conn driver.Conn, dialect string) driver.Conn {
	wc := &wrappedConn{wrapped: conn, dialect: dialect}
	_, execCtx := conn.(driver.ExecerContext)
	_, execLegacy := conn.(driver.Execer) //nolint:staticcheck // legacy drivers
	_, queryCtx := conn.(driver.QueryerContext)
	_, queryLegacy := conn.(driver.Queryer) //nolint:staticcheck // legacy drivers
	canExec, canQuery := execCtx || execLegacy, queryCtx || queryLegacy
	switch {
	case canExec && canQuery:
		return execQueryConn{wc}
	case canExec:
		return execConn{wc}
	case canQuery:
		return queryConn{wc}
	default:
		return wc
	}
}

// Unwrap returns the real driver connection.
func (c *wrappedConn) Unwrap() driver.Conn { return c.wrapped }

func (c *wrappedConn) Close() error              { return c.wrapped.Close() }
func (c *wrappedConn) Begin() (driver.Tx, error) { return c.wrapped.Begin() } //nolint:staticcheck // required by driver.Conn

func (c *wrappedConn) Prepare(query string) (driver.Stmt, error) {
	s, err := c.wrapped.Prepare(query)
	if err != nil {
		return nil, err
	}
	return c.wrapStmt(s, query), nil
}

func (c *wrappedConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	if preparer, ok := c.wrapped.(driver.ConnPrepareContext); ok {
		s, err := preparer.PrepareContext(ctx, query)
		if err != nil {
			return nil, err
		}
		return c.wrapStmt(s, query), nil
	}
	// As database/sql does for drivers without PrepareContext.
	s, err := c.wrapped.Prepare(query)
	if err != nil {
		return nil, err
	}
	select {
	default:
	case <-ctx.Done():
		_ = s.Close()
		return nil, ctx.Err()
	}
	return c.wrapStmt(s, query), nil
}

func (c *wrappedConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if beginner, ok := c.wrapped.(driver.ConnBeginTx); ok {
		return beginner.BeginTx(ctx, opts)
	}
	// As database/sql does for drivers without BeginTx.
	if opts.Isolation != 0 {
		return nil, errors.New("sql: driver does not support non-default isolation level")
	}
	if opts.ReadOnly {
		return nil, errors.New("sql: driver does not support read-only transactions")
	}
	if ctx.Done() == nil {
		return c.wrapped.Begin() //nolint:staticcheck // legacy path
	}
	tx, err := c.wrapped.Begin() //nolint:staticcheck // legacy path
	if err == nil {
		select {
		default:
		case <-ctx.Done():
			_ = tx.Rollback()
			return nil, ctx.Err()
		}
	}
	return tx, err
}

func (c *wrappedConn) Ping(ctx context.Context) error {
	if pinger, ok := c.wrapped.(driver.Pinger); ok {
		return pinger.Ping(ctx)
	}
	return nil
}

func (c *wrappedConn) ResetSession(ctx context.Context) error {
	if resetter, ok := c.wrapped.(driver.SessionResetter); ok {
		return resetter.ResetSession(ctx)
	}
	return nil
}

func (c *wrappedConn) IsValid() bool {
	if validator, ok := c.wrapped.(driver.Validator); ok {
		return validator.IsValid()
	}
	return true
}

// CheckNamedValue lets the driver accept its own argument types. ErrSkip
// sends database/sql to its default conversion, as if this method did not
// exist.
func (c *wrappedConn) CheckNamedValue(nv *driver.NamedValue) error {
	if checker, ok := c.wrapped.(driver.NamedValueChecker); ok {
		return checker.CheckNamedValue(nv)
	}
	return driver.ErrSkip
}

func (c *wrappedConn) execContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	start := time.Now()
	var (
		res driver.Result
		err error
	)
	switch execer := c.wrapped.(type) {
	case driver.ExecerContext:
		res, err = execer.ExecContext(ctx, query, args)
	case driver.Execer: //nolint:staticcheck // legacy drivers
		var values []driver.Value
		if values, err = namedValuesToValues(args); err != nil {
			return nil, err
		}
		select {
		default:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		res, err = execer.Exec(query, values)
	default:
		return nil, driver.ErrSkip
	}
	c.capture(ctx, query, start, res, err)
	return res, err
}

func (c *wrappedConn) queryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	start := time.Now()
	var (
		rows driver.Rows
		err  error
	)
	switch queryer := c.wrapped.(type) {
	case driver.QueryerContext:
		rows, err = queryer.QueryContext(ctx, query, args)
	case driver.Queryer: //nolint:staticcheck // legacy drivers
		var values []driver.Value
		if values, err = namedValuesToValues(args); err != nil {
			return nil, err
		}
		select {
		default:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		rows, err = queryer.Query(query, values)
	default:
		return nil, driver.ErrSkip
	}
	c.capture(ctx, query, start, nil, err)
	return rows, err
}

// capture records the query. ErrSkip means the driver did not run it and
// database/sql will try again through a prepared statement; recording it
// here as well would count the query twice.
func (c *wrappedConn) capture(ctx context.Context, query string, start time.Time, res driver.Result, err error) {
	if errors.Is(err, driver.ErrSkip) {
		return
	}
	defer func() { _ = recover() }() // a driver's RowsAffected may panic

	rows := -1
	if err == nil && res != nil {
		if n, rerr := res.RowsAffected(); rerr == nil && n >= 0 {
			rows = int(n)
		}
	}
	durationMs := int(time.Since(start).Round(time.Millisecond) / time.Millisecond)
	client().captureSQL(ctx, query, durationMs, rows, c.dialect)
}

func (c *wrappedConn) wrapStmt(s driver.Stmt, query string) driver.Stmt {
	ws := &wrappedStmt{wrapped: s, conn: c, query: query}
	// database/sql converts arguments differently for statements that have
	// a ColumnConverter, so only statements that have one may show one.
	if _, ok := s.(driver.ColumnConverter); ok { //nolint:staticcheck // legacy drivers
		return &wrappedStmtWithConverter{ws}
	}
	return ws
}

type wrappedStmt struct {
	wrapped driver.Stmt
	conn    *wrappedConn
	query   string
}

func (s *wrappedStmt) Close() error  { return s.wrapped.Close() }
func (s *wrappedStmt) NumInput() int { return s.wrapped.NumInput() }

func (s *wrappedStmt) Exec(args []driver.Value) (driver.Result, error) {
	start := time.Now()
	res, err := s.wrapped.Exec(args) //nolint:staticcheck // legacy path
	s.conn.capture(context.Background(), s.query, start, res, err)
	return res, err
}

func (s *wrappedStmt) Query(args []driver.Value) (driver.Rows, error) {
	start := time.Now()
	rows, err := s.wrapped.Query(args) //nolint:staticcheck // legacy path
	s.conn.capture(context.Background(), s.query, start, nil, err)
	return rows, err
}

func (s *wrappedStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	start := time.Now()
	var (
		res driver.Result
		err error
	)
	if execer, ok := s.wrapped.(driver.StmtExecContext); ok {
		res, err = execer.ExecContext(ctx, args)
	} else {
		// As database/sql does for statements without ExecContext.
		var values []driver.Value
		if values, err = namedValuesToValues(args); err != nil {
			return nil, err
		}
		select {
		default:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		res, err = s.wrapped.Exec(values) //nolint:staticcheck // legacy path
	}
	s.conn.capture(ctx, s.query, start, res, err)
	return res, err
}

func (s *wrappedStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	start := time.Now()
	var (
		rows driver.Rows
		err  error
	)
	if queryer, ok := s.wrapped.(driver.StmtQueryContext); ok {
		rows, err = queryer.QueryContext(ctx, args)
	} else {
		var values []driver.Value
		if values, err = namedValuesToValues(args); err != nil {
			return nil, err
		}
		select {
		default:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		rows, err = s.wrapped.Query(values) //nolint:staticcheck // legacy path
	}
	s.conn.capture(ctx, s.query, start, nil, err)
	return rows, err
}

// CheckNamedValue mirrors the order database/sql uses: the statement's own
// checker, then the connection's, then the default conversion.
func (s *wrappedStmt) CheckNamedValue(nv *driver.NamedValue) error {
	if checker, ok := s.wrapped.(driver.NamedValueChecker); ok {
		return checker.CheckNamedValue(nv)
	}
	if checker, ok := s.conn.wrapped.(driver.NamedValueChecker); ok {
		return checker.CheckNamedValue(nv)
	}
	return driver.ErrSkip
}

type wrappedStmtWithConverter struct{ *wrappedStmt }

func (s *wrappedStmtWithConverter) ColumnConverter(idx int) driver.ValueConverter {
	return s.wrapped.(driver.ColumnConverter).ColumnConverter(idx) //nolint:staticcheck // legacy drivers
}

func namedValuesToValues(named []driver.NamedValue) ([]driver.Value, error) {
	values := make([]driver.Value, len(named))
	for i, param := range named {
		if len(param.Name) > 0 {
			return nil, errors.New("sql: driver does not support the use of Named Parameters")
		}
		values[i] = param.Value
	}
	return values, nil
}

var (
	_ driver.Driver             = (*wrappedDriver)(nil)
	_ driver.DriverContext      = (*wrappedDriver)(nil)
	_ driver.Connector          = (*wrappedConnector)(nil)
	_ driver.Conn               = (*wrappedConn)(nil)
	_ driver.ConnBeginTx        = (*wrappedConn)(nil)
	_ driver.ConnPrepareContext = (*wrappedConn)(nil)
	_ driver.Pinger             = (*wrappedConn)(nil)
	_ driver.SessionResetter    = (*wrappedConn)(nil)
	_ driver.Validator          = (*wrappedConn)(nil)
	_ driver.NamedValueChecker  = (*wrappedConn)(nil)
	_ driver.ExecerContext      = execQueryConn{}
	_ driver.QueryerContext     = execQueryConn{}
	_ driver.Stmt               = (*wrappedStmt)(nil)
	_ driver.StmtExecContext    = (*wrappedStmt)(nil)
	_ driver.StmtQueryContext   = (*wrappedStmt)(nil)
	_ driver.NamedValueChecker  = (*wrappedStmt)(nil)
)
