package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// StatementTrace counts the statements and written rows that reach the
// database driver, and how long each write transaction stays open, while
// Enabled is set. With SampleLiveHeap also set, it collects garbage before
// each statement and records the largest live heap it sees.
type StatementTrace struct {
	Enabled         atomic.Bool
	SampleLiveHeap  atomic.Bool
	BeforeStatement func(string)

	mu                  sync.Mutex
	statements          int64
	clockReads          int64
	ledgerLocks         int64
	wideRunReads        int64
	bearerPrefixReads   int64
	authorityReads      int64
	quotaExpirySweeps   int64
	splitAdmissionReads int64
	rowsWritten         int64
	transactions        int64
	held                time.Duration
	longest             time.Duration
	peakLive            uint64
}

// StatementTraceTotals is one reading of a StatementTrace.
type StatementTraceTotals struct {
	Statements, RowsWritten, Transactions int64
	ClockReads                            int64
	LedgerLocks                           int64
	WideRunReads                          int64
	BearerPrefixReads                     int64
	AuthorityReads                        int64
	QuotaExpirySweeps                     int64
	SplitAdmissionReads                   int64
	Held, Longest                         time.Duration
	PeakLiveHeap                          uint64
}

// Take returns the totals since the last Take and starts counting afresh.
func (t *StatementTrace) Take() StatementTraceTotals {
	t.mu.Lock()
	defer t.mu.Unlock()
	totals := StatementTraceTotals{
		Statements: t.statements, RowsWritten: t.rowsWritten, Transactions: t.transactions,
		ClockReads: t.clockReads, LedgerLocks: t.ledgerLocks, WideRunReads: t.wideRunReads, BearerPrefixReads: t.bearerPrefixReads, AuthorityReads: t.authorityReads,
		QuotaExpirySweeps: t.quotaExpirySweeps, SplitAdmissionReads: t.splitAdmissionReads,
		Held: t.held, Longest: t.longest, PeakLiveHeap: t.peakLive,
	}
	t.statements, t.rowsWritten, t.transactions, t.held, t.longest, t.peakLive = 0, 0, 0, 0, 0, 0
	t.clockReads, t.ledgerLocks, t.wideRunReads, t.bearerPrefixReads, t.authorityReads = 0, 0, 0, 0, 0
	t.quotaExpirySweeps, t.splitAdmissionReads = 0, 0
	return totals
}

func (t *StatementTrace) statement(query string) {
	if !t.Enabled.Load() {
		return
	}
	if t.BeforeStatement != nil {
		t.BeforeStatement(query)
	}
	var live uint64
	if t.SampleLiveHeap.Load() {
		live = LiveHeapForTest()
	}
	t.mu.Lock()
	t.statements++
	if query == `SELECT pg_advisory_xact_lock(hashtext($1))` {
		t.ledgerLocks++
	}
	if query == databaseTimeSQL(DialectPostgres) {
		t.clockReads++
	}
	if strings.Contains(query, "manifest_record") && strings.Contains(query, "FROM nodes WHERE team=") && strings.Contains(query, "ORDER BY seq,node_id") {
		t.wideRunReads++
	}
	if strings.Contains(query, "SELECT "+capabilityRecordColumns+" FROM capabilities") {
		t.authorityReads++
	}
	if strings.HasPrefix(query, "SELECT prefix FROM capabilities WHERE digest=") {
		t.bearerPrefixReads++
	}
	if strings.HasPrefix(query, "UPDATE quota_reservations SET state='released'") && strings.Contains(query, "expires_at<=") {
		t.quotaExpirySweeps++
	}
	if !strings.Contains(query, "UNION") &&
		(strings.HasPrefix(query, "SELECT key FROM concurrency_holders WHERE team=") ||
			strings.HasPrefix(query, "SELECT key FROM concurrency_waiters WHERE team=")) {
		t.splitAdmissionReads++
	}
	t.peakLive = max(t.peakLive, live)
	t.mu.Unlock()
}

// LiveHeapForTest collects garbage and returns the bytes still reachable.
func LiveHeapForTest() uint64 {
	runtime.GC()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return stats.HeapAlloc
}

func (t *StatementTrace) wrote(result driver.Result) {
	if !t.Enabled.Load() || result == nil {
		return
	}
	if rows, err := result.RowsAffected(); err == nil {
		t.mu.Lock()
		t.rowsWritten += rows
		t.mu.Unlock()
	}
}

func (t *StatementTrace) finished(started time.Time) {
	if !t.Enabled.Load() {
		return
	}
	held := time.Since(started)
	t.mu.Lock()
	t.transactions++
	t.held += held
	t.longest = max(t.longest, held)
	t.mu.Unlock()
}

var traceDriverSequence atomic.Uint64

// OpenTracedSQLiteForTest opens the SQLite database at path through the
// store's own driver with trace observing every statement.
func OpenTracedSQLiteForTest(t testing.TB, path string, trace *StatementTrace, opts ...Option) *Store {
	t.Helper()
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		if err := preparePrivateSQLite(context.Background(), path); err != nil {
			t.Fatal(err)
		}
	}
	name := fmt.Sprintf("sparkwing_traced_sqlite_%d", traceDriverSequence.Add(1))
	sql.Register(name, tracingDriver{base: statementCachingDriver{}, trace: trace})
	st, err := openSQL(t.Context(), name, sqliteDSN(path), DialectSQLite, path, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// OpenTracedPostgresForTest opens dsn through pgx with trace observing
// every statement.
func OpenTracedPostgresForTest(t testing.TB, dsn string, trace *StatementTrace, opts ...Option) *Store {
	t.Helper()
	cfg, err := postgresConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	connection := stdlib.RegisterConnConfig(cfg)
	t.Cleanup(func() { stdlib.UnregisterConnConfig(connection) })
	name := fmt.Sprintf("sparkwing_traced_pgx_%d", traceDriverSequence.Add(1))
	sql.Register(name, tracingDriver{base: stdlib.GetDefaultDriver(), trace: trace})
	st, err := openSQL(t.Context(), name, connection, DialectPostgres, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// OpenTracedControllerPostgresForTest counts queries on the production controller store.
func OpenTracedControllerPostgresForTest(t testing.TB, dsn string, trace *StatementTrace, opts ...Option) *Store {
	t.Helper()
	cfg, err := postgresConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Tracer = controllerQueryTrace{trace}
	st, err := openControllerPostgresConfig(t.Context(), cfg, func(err error) { t.Error(err) }, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

type controllerQueryTrace struct{ trace *StatementTrace }

func (c controllerQueryTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	// hack: The leader-lock watchdog uses another connection and is not part of
	// the traced request. Its tick can otherwise make exact budgets flaky.
	if data.SQL != controllerLeaderLockProbeSQL {
		c.trace.statement(data.SQL)
	}
	return ctx
}

func (controllerQueryTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type tracingDriver struct {
	base  driver.Driver
	trace *StatementTrace
}

func (d tracingDriver) Open(name string) (driver.Conn, error) {
	conn, err := d.base.Open(name)
	if err != nil {
		return nil, err
	}
	return &tracingConn{Conn: conn, trace: d.trace}, nil
}

// hack: each optional interface forwards to the wrapped connection, or answers driver.ErrSkip so database/sql
// takes the path the wrapped driver would have made it take.
type tracingConn struct {
	driver.Conn
	trace *StatementTrace
}

func (c *tracingConn) controllerConnectionID() uint64 {
	if sqlite, ok := c.Conn.(*statementCachingConn); ok {
		return sqlite.controllerConnectionID()
	}
	return 0
}

func (c *tracingConn) Prepare(query string) (driver.Stmt, error) {
	return c.PrepareContext(context.Background(), query)
}

func (c *tracingConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	var stmt driver.Stmt
	var err error
	if prepare, ok := c.Conn.(driver.ConnPrepareContext); ok {
		stmt, err = prepare.PrepareContext(ctx, query)
	} else {
		stmt, err = c.Conn.Prepare(query)
	}
	if err != nil {
		return nil, err
	}
	return &tracingStmt{Stmt: stmt, trace: c.trace, query: query}, nil
}

func (c *tracingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	exec, ok := c.Conn.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	c.trace.statement(query)
	result, err := exec.ExecContext(ctx, query, args)
	c.trace.wrote(result)
	return result, err
}

func (c *tracingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	query2, ok := c.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	c.trace.statement(query)
	return query2.QueryContext(ctx, query, args)
}

func (c *tracingConn) BeginTx(ctx context.Context, options driver.TxOptions) (driver.Tx, error) {
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, options)
	if err != nil || options.ReadOnly {
		return tx, err
	}
	return &tracingTx{Tx: tx, trace: c.trace, started: time.Now()}, nil
}

func (c *tracingConn) CheckNamedValue(value *driver.NamedValue) error {
	if check, ok := c.Conn.(driver.NamedValueChecker); ok {
		return check.CheckNamedValue(value)
	}
	return driver.ErrSkip
}

func (c *tracingConn) Ping(ctx context.Context) error {
	if ping, ok := c.Conn.(driver.Pinger); ok {
		return ping.Ping(ctx)
	}
	return nil
}

func (c *tracingConn) ResetSession(ctx context.Context) error {
	if reset, ok := c.Conn.(driver.SessionResetter); ok {
		return reset.ResetSession(ctx)
	}
	return nil
}

func (c *tracingConn) IsValid() bool {
	if valid, ok := c.Conn.(driver.Validator); ok {
		return valid.IsValid()
	}
	return true
}

type tracingTx struct {
	driver.Tx
	trace   *StatementTrace
	started time.Time
}

func (t *tracingTx) Commit() error {
	err := t.Tx.Commit()
	t.trace.finished(t.started)
	return err
}

func (t *tracingTx) Rollback() error {
	err := t.Tx.Rollback()
	t.trace.finished(t.started)
	return err
}

type tracingStmt struct {
	driver.Stmt
	trace *StatementTrace
	query string
}

func (s *tracingStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	s.trace.statement(s.query)
	result, err := s.Stmt.(driver.StmtExecContext).ExecContext(ctx, args)
	s.trace.wrote(result)
	return result, err
}

func (s *tracingStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	s.trace.statement(s.query)
	return s.Stmt.(driver.StmtQueryContext).QueryContext(ctx, args)
}

func (s *tracingStmt) CheckNamedValue(value *driver.NamedValue) error {
	if check, ok := s.Stmt.(driver.NamedValueChecker); ok {
		return check.CheckNamedValue(value)
	}
	return driver.ErrSkip
}

func TestControllerStatementTraceExcludesLeaderLockProbe(t *testing.T) {
	trace := &StatementTrace{}
	trace.Enabled.Store(true)
	queryTrace := controllerQueryTrace{trace}
	queryTrace.TraceQueryStart(t.Context(), nil, pgx.TraceQueryStartData{SQL: controllerLeaderLockProbeSQL})
	queryTrace.TraceQueryStart(t.Context(), nil, pgx.TraceQueryStartData{SQL: "SELECT pg_backend_pid()"})
	if got := trace.Take().Statements; got != 1 {
		t.Fatalf("recorded %d request statements, want one", got)
	}
}
