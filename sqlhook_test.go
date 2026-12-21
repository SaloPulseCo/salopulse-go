package salopulse

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"testing"
)

// A driver-specific argument type that only the driver knows how to convert.
type special struct{ v int }

type driverCalls struct {
	ping, beginTx, reset, valid, directExec, directQuery, stmtExec, stmtQuery, connectorClose atomic.Int32
}

// ---- a modern driver: every optional interface -----------------------------

type fullDriver struct {
	calls *driverCalls
	// skipWithArgs makes direct queries with arguments answer ErrSkip, as
	// go-sql-driver/mysql does without interpolateParams.
	skipWithArgs bool
}

func (d *fullDriver) Open(string) (driver.Conn, error) { return &fullConn{d: d}, nil }

type fullConn struct{ d *fullDriver }

func (c *fullConn) Prepare(q string) (driver.Stmt, error) { return &fullStmt{c: c}, nil }
func (c *fullConn) Close() error                          { return nil }
func (c *fullConn) Begin() (driver.Tx, error)             { return fakeTx{}, nil }
func (c *fullConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	c.d.calls.beginTx.Add(1)
	return fakeTx{}, nil
}
func (c *fullConn) PrepareContext(_ context.Context, q string) (driver.Stmt, error) {
	return &fullStmt{c: c}, nil
}
func (c *fullConn) Ping(context.Context) error         { c.d.calls.ping.Add(1); return nil }
func (c *fullConn) ResetSession(context.Context) error { c.d.calls.reset.Add(1); return nil }
func (c *fullConn) IsValid() bool                      { c.d.calls.valid.Add(1); return true }
func (c *fullConn) CheckNamedValue(nv *driver.NamedValue) error {
	if s, ok := nv.Value.(special); ok {
		nv.Value = int64(s.v)
		return nil
	}
	return driver.ErrSkip
}
func (c *fullConn) ExecContext(_ context.Context, _ string, args []driver.NamedValue) (driver.Result, error) {
	if c.d.skipWithArgs && len(args) > 0 {
		return nil, driver.ErrSkip
	}
	c.d.calls.directExec.Add(1)
	return driver.RowsAffected(3), nil
}
func (c *fullConn) QueryContext(_ context.Context, _ string, args []driver.NamedValue) (driver.Rows, error) {
	if c.d.skipWithArgs && len(args) > 0 {
		return nil, driver.ErrSkip
	}
	c.d.calls.directQuery.Add(1)
	return &fakeRows{}, nil
}

type fullStmt struct{ c *fullConn }

func (*fullStmt) Close() error  { return nil }
func (*fullStmt) NumInput() int { return -1 }
func (*fullStmt) Exec([]driver.Value) (driver.Result, error) {
	return nil, errors.New("legacy Exec used")
}
func (*fullStmt) Query([]driver.Value) (driver.Rows, error) {
	return nil, errors.New("legacy Query used")
}
func (s *fullStmt) ExecContext(context.Context, []driver.NamedValue) (driver.Result, error) {
	s.c.d.calls.stmtExec.Add(1)
	return driver.RowsAffected(1), nil
}
func (s *fullStmt) QueryContext(context.Context, []driver.NamedValue) (driver.Rows, error) {
	s.c.d.calls.stmtQuery.Add(1)
	return &fakeRows{}, nil
}

// ---- a minimal driver: only what database/sql requires ---------------------
// Its statements accept the special type; its connections cannot run a
// statement directly.

type minimalDriver struct{ calls *driverCalls }

func (d *minimalDriver) Open(string) (driver.Conn, error) { return &minimalConn{d: d}, nil }

type minimalConn struct{ d *minimalDriver }

func (c *minimalConn) Prepare(string) (driver.Stmt, error) { return &minimalStmt{c: c}, nil }
func (c *minimalConn) Close() error                        { return nil }
func (c *minimalConn) Begin() (driver.Tx, error)           { return fakeTx{}, nil }

type minimalStmt struct{ c *minimalConn }

func (*minimalStmt) Close() error  { return nil }
func (*minimalStmt) NumInput() int { return -1 }
func (s *minimalStmt) Exec([]driver.Value) (driver.Result, error) {
	s.c.d.calls.stmtExec.Add(1)
	return driver.RowsAffected(1), nil
}
func (s *minimalStmt) Query([]driver.Value) (driver.Rows, error) {
	s.c.d.calls.stmtQuery.Add(1)
	return &fakeRows{}, nil
}
func (*minimalStmt) CheckNamedValue(nv *driver.NamedValue) error {
	if s, ok := nv.Value.(special); ok {
		nv.Value = int64(s.v)
		return nil
	}
	return driver.ErrSkip
}

// ---- a legacy driver: Execer/Queryer without context, ColumnConverter ------

type legacyDriver struct{ calls *driverCalls }

func (d *legacyDriver) Open(string) (driver.Conn, error) { return &legacyConn{d: d}, nil }

type legacyConn struct{ d *legacyDriver }

func (c *legacyConn) Prepare(string) (driver.Stmt, error) { return &legacyStmt{c: c}, nil }
func (c *legacyConn) Close() error                        { return nil }
func (c *legacyConn) Begin() (driver.Tx, error)           { return fakeTx{}, nil }
func (c *legacyConn) Exec(string, []driver.Value) (driver.Result, error) {
	c.d.calls.directExec.Add(1)
	return driver.RowsAffected(2), nil
}
func (c *legacyConn) Query(string, []driver.Value) (driver.Rows, error) {
	c.d.calls.directQuery.Add(1)
	return &fakeRows{}, nil
}

type legacyStmt struct{ c *legacyConn }

func (*legacyStmt) Close() error  { return nil }
func (*legacyStmt) NumInput() int { return 1 }
func (s *legacyStmt) Exec(args []driver.Value) (driver.Result, error) {
	s.c.d.calls.stmtExec.Add(1)
	if len(args) != 1 || args[0] != "converted" {
		return nil, fmt.Errorf("argument was not converted by the statement: %v", args)
	}
	return driver.RowsAffected(1), nil
}
func (*legacyStmt) Query([]driver.Value) (driver.Rows, error) { return &fakeRows{}, nil }
func (*legacyStmt) ColumnConverter(int) driver.ValueConverter { return constantConverter{} }

type constantConverter struct{}

func (constantConverter) ConvertValue(any) (driver.Value, error) { return "converted", nil }

type fakeTx struct{}

func (fakeTx) Commit() error   { return nil }
func (fakeTx) Rollback() error { return nil }

type fakeRows struct{}

func (*fakeRows) Columns() []string         { return []string{"a"} }
func (*fakeRows) Close() error              { return nil }
func (*fakeRows) Next([]driver.Value) error { return io.EOF }

// openDB opens a database on d without registering a driver name, so tests
// can run any number of times.
func openDB(t *testing.T, d driver.Driver) *sql.DB {
	t.Helper()
	var connector driver.Connector
	if dc, ok := d.(driver.DriverContext); ok {
		c, err := dc.OpenConnector("dsn")
		if err != nil {
			t.Fatal(err)
		}
		connector = c
	} else {
		connector = dsnConnector{dsn: "dsn", driver: d}
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// outcome runs the operations the wrapper used to break and describes how
// each one ended.
func outcome(db *sql.DB) []string {
	ctx := context.Background()
	describe := func(name string, err error) string {
		if err != nil {
			return name + ": " + err.Error()
		}
		return name + ": ok"
	}
	var out []string

	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err == nil {
		_ = tx.Rollback()
	}
	out = append(out, describe("serializable tx", err))

	tx, err = db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err == nil {
		_ = tx.Rollback()
	}
	out = append(out, describe("read-only tx", err))

	tx, err = db.BeginTx(ctx, nil)
	if err == nil {
		err = tx.Commit()
	}
	out = append(out, describe("default tx", err))

	_, err = db.ExecContext(ctx, "UPDATE t SET a = ?", special{7})
	out = append(out, describe("driver-specific argument", err))

	_, err = db.ExecContext(ctx, "UPDATE t SET a = ?", struct{ unsupported int }{1})
	out = append(out, describe("unsupported argument", err))

	_, err = db.ExecContext(ctx, "UPDATE t SET a = @a", sql.Named("a", 1))
	out = append(out, describe("named argument", err))

	rows, err := db.QueryContext(ctx, "SELECT a FROM t WHERE id = ?", 1)
	if err == nil {
		err = rows.Close()
	}
	out = append(out, describe("query", err))

	stmt, err := db.PrepareContext(ctx, "SELECT a FROM t WHERE id = ?")
	if err == nil {
		var r *sql.Rows
		if r, err = stmt.QueryContext(ctx, 1); err == nil {
			_ = r.Close()
		}
		_ = stmt.Close()
	}
	out = append(out, describe("prepared query", err))

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = db.ExecContext(cancelled, "UPDATE t SET a = 1")
	out = append(out, describe("cancelled context", err))

	out = append(out, describe("ping", db.PingContext(ctx)))
	return out
}

// Wrapping a driver must change nothing about how database/sql behaves on
// top of it. The old wrapper hid BeginTx (no isolation levels, no read-only
// transactions), the driver's argument checker and Ping.
func TestWrapDriverBehavesLikeTheBareDriver(t *testing.T) {
	newMiddlewareClient(t, Config{})

	drivers := map[string]func(*driverCalls) driver.Driver{
		"full":          func(c *driverCalls) driver.Driver { return &fullDriver{calls: c} },
		"full, ErrSkip": func(c *driverCalls) driver.Driver { return &fullDriver{calls: c, skipWithArgs: true} },
		"minimal":       func(c *driverCalls) driver.Driver { return &minimalDriver{calls: c} },
		"legacy":        func(c *driverCalls) driver.Driver { return &legacyDriver{calls: c} },
	}
	for name, build := range drivers {
		bareCalls, wrappedCalls := &driverCalls{}, &driverCalls{}
		bare := outcome(openDB(t, build(bareCalls)))
		wrapped := outcome(openDB(t, WrapDriver(build(wrappedCalls), "postgres")))

		for i := range bare {
			if bare[i] != wrapped[i] {
				t.Errorf("%s driver\n  bare:    %s\n  wrapped: %s", name, bare[i], wrapped[i])
			}
		}
		if b, w := bareCalls.snapshot(), wrappedCalls.snapshot(); b != w {
			t.Errorf("%s driver: the real driver saw different calls\n  bare:    %s\n  wrapped: %s", name, b, w)
		}
	}
}

func (c *driverCalls) snapshot() string {
	return fmt.Sprintf("ping=%d beginTx=%d directExec=%d directQuery=%d stmtExec=%d stmtQuery=%d",
		c.ping.Load(), c.beginTx.Load(), c.directExec.Load(), c.directQuery.Load(), c.stmtExec.Load(), c.stmtQuery.Load())
}

func TestWrapDriverSanityOfTheFullDriver(t *testing.T) {
	newMiddlewareClient(t, Config{})
	calls := &driverCalls{}
	got := outcome(openDB(t, WrapDriver(&fullDriver{calls: calls}, "postgres")))
	for _, line := range got[:4] {
		if line[len(line)-4:] != ": ok" {
			t.Errorf("%s", line)
		}
	}
	if calls.ping.Load() != 1 || calls.beginTx.Load() != 3 {
		t.Errorf("driver calls: %s", calls.snapshot())
	}
	if calls.reset.Load() == 0 {
		t.Error("ResetSession never reached the driver")
	}
}

func TestWrappedQueriesAreRecordedOnceAndTiedToTheRequest(t *testing.T) {
	for _, skip := range []bool{false, true} {
		ingest, c, _ := newMiddlewareClient(t, Config{})
		db := openDB(t, WrapDriver(&fullDriver{calls: &driverCalls{}, skipWithArgs: skip}, "mysql"))
		ctx, rc := requestCtx("/q")

		rows, err := db.QueryContext(ctx, `SELECT a FROM t WHERE name = "bob" AND id = ?`, 1)
		if err != nil {
			t.Fatal(err)
		}
		_ = rows.Close()
		if _, err := db.ExecContext(ctx, "UPDATE t SET a = 5 WHERE id = ?", 1); err != nil {
			t.Fatal(err)
		}
		stmt, err := db.PrepareContext(ctx, "DELETE FROM t WHERE id = ?")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := stmt.ExecContext(ctx, 1); err != nil {
			t.Fatal(err)
		}
		_ = stmt.Close()

		if got := rc.sqlCount(); got != 3 {
			t.Errorf("skip=%v: queries tied to the request = %d, want 3 (one per statement)", skip, got)
		}
		c.rt.Load().flushRequestScopeEvents(rc)
		c.Flush()

		events := ingest.byType("sql")
		if len(events) != 3 {
			t.Fatalf("skip=%v: sql events = %d, want 3", skip, len(events))
		}
		for _, e := range events {
			if eventEnvelope(e)["request_id"] != rc.RequestID {
				t.Errorf("skip=%v: event without the request id: %v", skip, eventData(e)["query"])
			}
			if eventEnvelope(e)["database_dialect"] != "mysql" {
				t.Errorf("skip=%v: dialect = %v", skip, eventEnvelope(e)["database_dialect"])
			}
		}
		// MySQL rules: the double-quoted token is a string.
		if got := eventData(events[0])["query"]; got != "SELECT a FROM t WHERE name = ? AND id = ?" {
			t.Errorf("skip=%v: query = %q", skip, got)
		}
		if got := eventData(events[1])["rows_returned"]; got != float64(3) && got != float64(1) {
			t.Errorf("skip=%v: rows for UPDATE = %v", skip, got)
		}
	}
}

func TestEachWrappedDriverKeepsItsOwnDialect(t *testing.T) {
	ingest, c, _ := newMiddlewareClient(t, Config{})
	pg := openDB(t, WrapDriver(&fullDriver{calls: &driverCalls{}}, "pgx"))
	my := openDB(t, WrapDriver(&fullDriver{calls: &driverCalls{}}, "mysql"))
	none := openDB(t, WrapDriver(&fullDriver{calls: &driverCalls{}}, ""))

	ctx := context.Background()
	for _, db := range []*sql.DB{pg, my, none} {
		if _, err := db.ExecContext(ctx, "UPDATE t SET a = 1"); err != nil {
			t.Fatal(err)
		}
	}
	c.Flush()

	events := ingest.byType("sql")
	if len(events) != 3 {
		t.Fatalf("sql events = %d", len(events))
	}
	got := []any{
		eventEnvelope(events[0])["database_dialect"],
		eventEnvelope(events[1])["database_dialect"],
	}
	if got[0] != "postgres" || got[1] != "mysql" {
		t.Errorf("dialects = %v, want postgres and mysql", got)
	}
}

type closingConnector struct {
	driver.Connector
	calls *driverCalls
}

func (c closingConnector) Close() error { c.calls.connectorClose.Add(1); return nil }

func TestWrapConnector(t *testing.T) {
	ingest, c, _ := newMiddlewareClient(t, Config{})
	calls := &driverCalls{}
	inner := closingConnector{Connector: dsnConnector{dsn: "dsn", driver: &fullDriver{calls: calls}}, calls: calls}

	db := sql.OpenDB(WrapConnector(inner, "postgres"))
	if _, err := db.ExecContext(context.Background(), "UPDATE t SET a = 'x'"); err != nil {
		t.Fatal(err)
	}

	// Code that needs the driver's own connection can still reach it.
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	err = conn.Raw(func(dc any) error {
		unwrapper, ok := dc.(interface{ Unwrap() driver.Conn })
		if !ok {
			return errors.New("no Unwrap method")
		}
		if _, ok := unwrapper.Unwrap().(*fullConn); !ok {
			return fmt.Errorf("Unwrap returned %T", unwrapper.Unwrap())
		}
		return nil
	})
	if err != nil {
		t.Error(err)
	}
	_ = conn.Close()

	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if calls.connectorClose.Load() != 1 {
		t.Error("closing the database did not close the real connector")
	}
	c.Flush()
	if got := eventData(ingest.byType("sql")[0])["query"]; got != "UPDATE t SET a = ?" {
		t.Errorf("query = %q", got)
	}
}

var registerOnce sync.Once

func TestWrapDriverThroughSQLRegister(t *testing.T) {
	ingest, c, _ := newMiddlewareClient(t, Config{})
	registerOnce.Do(func() {
		sql.Register("salopulse-test-minimal", WrapDriver(&minimalDriver{calls: &driverCalls{}}, "sqlite"))
	})
	db, err := sql.Open("salopulse-test-minimal", "dsn")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("INSERT INTO t VALUES (?)", special{1}); err != nil {
		t.Fatalf("statement-level argument checker was lost: %v", err)
	}
	c.Flush()
	if n := len(ingest.byType("sql")); n != 1 {
		t.Errorf("sql events = %d, want 1", n)
	}
}

func TestWrappedDriverWorksWhileSDKIsDisabled(t *testing.T) {
	useDefault(t, &Client{})
	db := openDB(t, WrapDriver(&fullDriver{calls: &driverCalls{}}, "postgres"))
	if _, err := db.Exec("UPDATE t SET a = 1"); err != nil {
		t.Fatal(err)
	}
}
