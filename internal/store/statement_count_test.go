package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
)

// StatementCount is what the store sent to SQLite between two reads of a counter. StandingReads counts the
// teams whose Cloud standing was read, PaymentModeReads the reads of the payment mode setting, and RunReads
// the runs decoded from their stored row. RunWrites counts updates of the run row.
type StatementCount struct {
	ControllerSchedulingReads                                                                                                int
	Statements, ReadTransactions, WriteTransactions, Writes, TeamLocks, StandingReads, PaymentModeReads, RunReads, RunWrites int
}

// StatementCounter counts the statements and transactions a store sends to SQLite.
type StatementCounter struct {
	mu      sync.Mutex
	count   StatementCount
	queries []string
}

// Take returns the count since the last Take and starts a new one.
func (c *StatementCounter) Take() StatementCount {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.count
	c.count = StatementCount{}
	c.queries = nil
	return out
}

// TakeQueries returns the statement counts and exact SQL strings sent since the last Take/TakeQueries.
func (c *StatementCounter) TakeQueries() (StatementCount, []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.count
	queries := slices.Clone(c.queries)
	c.count = StatementCount{}
	c.queries = nil
	return out, queries
}

func (c *StatementCounter) statement(query string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.queries = append(c.queries, query)
	c.count.Statements++
	if strings.HasPrefix(query, "SELECT "+controllerRunScheduling+" FROM runs") {
		c.count.ControllerSchedulingReads++
	}
	verb, _, _ := strings.Cut(strings.TrimSpace(query), " ")
	switch strings.ToUpper(verb) {
	case "INSERT", "UPDATE", "DELETE":
		c.count.Writes++
	}
	if strings.HasPrefix(query, "SELECT name FROM teams WHERE name=?") {
		c.count.TeamLocks++
	}
	if strings.HasPrefix(query, "SELECT billing_trust,billing_trust_by,") {
		c.count.StandingReads++
	}
	if strings.Contains(query, "FROM settings WHERE key='payment_mode'") {
		c.count.PaymentModeReads++
	}
	if strings.HasPrefix(query, "UPDATE runs SET ") {
		c.count.RunWrites++
	}
	if strings.HasPrefix(query, "SELECT number,pipeline,status,request_json,spec_json,") {
		c.count.RunReads++
	}
}

func (c *StatementCounter) begin(read bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if read {
		c.count.ReadTransactions++
	} else {
		c.count.WriteTransactions++
	}
}

// TestOnlyCountStatements counts later statements on the SQLite store's
// operational connection and its WAL readers when present.
func (s *Store) TestOnlyCountStatements(t *testing.T) *StatementCounter {
	t.Helper()
	if s.dialect != DialectSQLite {
		t.Skip("statement counts read the SQLite driver")
	}
	var path string
	if err := s.db.QueryRowContext(t.Context(), `SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path); err != nil {
		t.Fatal(err)
	}
	counter := &StatementCounter{}
	counted := func(dsn string) *sql.DB {
		db := sql.OpenDB(countingConnector{dsn: dsn, counter: counter})
		db.SetMaxOpenConns(1)
		t.Cleanup(func() {
			if err := db.Close(); err != nil {
				t.Error(err)
			}
		})
		return db
	}
	writer, reader := s.db, s.sqliteReader
	s.db = counted(sqliteDSN(path))
	if reader != nil {
		dsn := sqliteReaderDSN(path)
		s.sqliteReader = &sqliteReader{pool: counted(dsn), claims: counted(dsn)}
	}
	t.Cleanup(func() { s.db, s.sqliteReader = writer, reader })
	return counter
}

// TestOnlyCountQueries counts the statements a store sends from now on, through the SQLite driver or through
// pgx's query tracer on PostgreSQL, so a statement budget can be checked on both dialects.
func (s *Store) TestOnlyCountQueries(t *testing.T) *StatementCounter {
	t.Helper()
	if s.dialect == DialectSQLite {
		return s.TestOnlyCountStatements(t)
	}
	conn, err := s.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var config *pgx.ConnConfig
	err = conn.Raw(func(driverConn any) error {
		config = driverConn.(*stdlib.Conn).Conn().Config().Copy()
		return nil
	})
	if err := errors.Join(err, conn.Close()); err != nil {
		t.Fatal(err)
	}
	counter := &StatementCounter{}
	config.Tracer = postgresStatementTracer{counter: counter}
	db := stdlib.OpenDB(*config)
	previous := s.db
	s.db = db
	t.Cleanup(func() {
		s.db = previous
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	counter.Take()
	return counter
}

type postgresStatementTracer struct{ counter *StatementCounter }

func (p postgresStatementTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	p.counter.statement(data.SQL)
	return ctx
}

func (postgresStatementTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type countingConnector struct {
	dsn     string
	counter *StatementCounter
}

func (c countingConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := statementCachingDriver{}.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &countingConn{statementCachingConn: conn.(*statementCachingConn), counter: c.counter}, nil
}

func (countingConnector) Driver() driver.Driver { return statementCachingDriver{} }

type countingConn struct {
	*statementCachingConn
	counter *StatementCounter
}

func (c *countingConn) Prepare(query string) (driver.Stmt, error) {
	return c.PrepareContext(context.Background(), query)
}

func (c *countingConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	c.counter.statement(query)
	return c.statementCachingConn.PrepareContext(ctx, query)
}

func (c *countingConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	c.counter.begin(opts.ReadOnly)
	return c.statementCachingConn.BeginTx(ctx, opts)
}

// ClaimableUnitQueuedPlan is PostgreSQL's plan for the empty-poll existence check over every unit kind,
// planned with sequential scans disabled so that only an index the predicates match avoids one.
func ClaimableUnitQueuedPlan(t *testing.T, s *Store, team string) string {
	t.Helper()
	query, args := claimableUnitQueuedSQL(team, []capability.UnitKind{capability.UnitNode, capability.UnitEval, capability.UnitTrigger, capability.UnitPlan})
	return explainWithoutSeqScan(t, s, query, args)
}

// LauncherClaimTeams runs the Cloud launcher's team list over its unit kinds under the default planner settings and
// returns the teams it lists and the plan. On PostgreSQL it also returns the shared buffers the executed plan touched
// from its root, and the unit rows that plan nodes reading nodes, triggers or eval_units read and then rejected.
func LauncherClaimTeams(t *testing.T, s *Store) (teams []string, plan string, buffers, rejected int) {
	t.Helper()
	query, args := claimTeamsSQL("", []capability.UnitKind{capability.UnitPlan, capability.UnitEval, capability.UnitNode})
	query = rewritePh(s.dialect, query)
	explain := `EXPLAIN QUERY PLAN `
	if s.dialect == DialectPostgres {
		explain = `EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) `
	}
	rows, err := s.db.QueryContext(t.Context(), explain+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for rows.Next() {
		var line string
		if s.dialect == DialectPostgres {
			err = rows.Scan(&line)
		} else {
			var id, parent, unused int
			err = rows.Scan(&id, &parent, &unused, &line)
		}
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, line)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	plan = strings.Join(lines, "\n")
	if s.dialect == DialectPostgres {
		var executed []struct {
			Plan executedPlan `json:"Plan"`
		}
		if err := json.Unmarshal([]byte(plan), &executed); err != nil || len(executed) != 1 {
			t.Fatalf("unreadable plan %v:\n%s", err, plan)
		}
		buffers = executed[0].Plan.Hit + executed[0].Plan.Read
		rejected = executed[0].Plan.unitRowsRejected()
	}
	listed, err := s.db.QueryContext(t.Context(), query, args...)
	if err != nil {
		t.Fatal(err)
	}
	for listed.Next() {
		var team string
		var ordinal int64
		if err := listed.Scan(&team, &ordinal); err != nil {
			t.Fatal(err)
		}
		teams = append(teams, team)
	}
	if err := errors.Join(listed.Err(), listed.Close()); err != nil {
		t.Fatal(err)
	}
	return teams, plan, buffers, rejected
}

type executedPlan struct {
	Relation  string         `json:"Relation Name"`
	Hit       int            `json:"Shared Hit Blocks"`
	Read      int            `json:"Shared Read Blocks"`
	Filtered  int            `json:"Rows Removed by Filter"`
	Rechecked int            `json:"Rows Removed by Index Recheck"`
	Loops     int            `json:"Actual Loops"`
	Plans     []executedPlan `json:"Plans"`
}

func (p executedPlan) unitRowsRejected() int {
	n := 0
	if slices.Contains([]string{"nodes", "triggers", "eval_units"}, p.Relation) {
		n = (p.Filtered + p.Rechecked) * max(p.Loops, 1)
	}
	for _, child := range p.Plans {
		n += child.unitRowsRejected()
	}
	return n
}

func explainWithoutSeqScan(t *testing.T, s *Store, query string, args []any) string {
	t.Helper()
	if s.dialect != DialectPostgres {
		t.Skip("the plan guard reads the PostgreSQL planner")
	}
	tx, err := s.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(t.Context(), `SET LOCAL enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.QueryContext(t.Context(), `EXPLAIN `+rewritePh(DialectPostgres, query), args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(plan, "\n")
}
