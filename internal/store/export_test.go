package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

// DB exposes the store's own pool to this package's tests.
func (s *Store) DB() *sql.DB { return s.db }

// ErrClaimCapacityUnavailableForTest distinguishes a full group from other claim refusals.
var ErrClaimCapacityUnavailableForTest = errClaimCapacityUnavailable

// SetTestClock overrides the store clock until the test ends.
func (s *Store) SetTestClock(t testing.TB, clock func() time.Time) {
	original, pinned := s.clock, s.pinnedClock
	t.Cleanup(func() { s.clock, s.pinnedClock = original, pinned })
	s.clock, s.pinnedClock = clock, s.now
}

// WithTestWallClock injects wall time without bypassing the production clock floor.
func WithTestWallClock(clock func() time.Time) Option {
	return Option{apply: func(s *Store) {
		s.clock, s.pinnedClock, s.wallClock = nil, nil, clock
	}}
}

// SetTestBusyTimeout makes every SQLite store this process opens use ms as
// its busy_timeout until the test ends.
func SetTestBusyTimeout(t testing.TB, ms int) {
	original := busyTimeoutMS
	t.Cleanup(func() { busyTimeoutMS = original })
	busyTimeoutMS = ms
}

// TestOnlySeedGitHubInstallation binds an installation with no webhook or connect authority.
func (t *Tenant) TestOnlySeedGitHubInstallation(ctx context.Context, in GitHubAppInstallation, now time.Time) (GitHubAppInstallation, error) {
	var out GitHubAppInstallation
	err := t.s.inTx(ctx, func(tx *storeTx) error {
		var err error
		out, err = t.bindGitHubInstallationTx(ctx, tx, in, now)
		return err
	})
	return out, err
}

// TestOnlyCreateTeam registers a team with no account and no tombstone check.
func (o *Operator) TestOnlyCreateTeam(ctx context.Context, team Team) error {
	team = NormalizeTeam(team)
	if team == "" {
		return ErrNoTeam
	}
	return o.s.inTx(ctx, func(tx *storeTx) error { return registerTeamTx(ctx, tx, team) })
}

// CloudSizeLabelSQL exposes the claim query's size-label rule to the dialect parity test.
var CloudSizeLabelSQL = cloudSizeLabelSQL

// TestOnlySeedSealedRun inserts a successful executed run with a sealed
// provenance, options and submitted environment names, bypassing intake.
func (t *Tenant) TestOnlySeedSealedRun(ctx context.Context, id, pipeline string, repo runspec.RepoKey, sha string, provenance runspec.Provenance, options runspec.Options, finished time.Time, env ...string) error {
	request := runspec.Request{Pipeline: pipeline, Git: runspec.Git{SHA: sha, Repository: runspec.Repository{Key: repo}}, Options: options, Env: runspec.EnvSnapshot{Names: env}}
	body, err := json.Marshal(runspec.SealedRequest{Version: 1, Request: request, Provenance: provenance, ProofEligible: request.ProofEligible()})
	if err != nil {
		return err
	}
	return t.s.inTx(ctx, func(tx *storeTx) error {
		_, err := tx.execContext(ctx, `INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,git_sha,provenance_sha,repo_key,dispatch,intake_mode,created_subject_kind,created_principal,created_at,started_at,finished_at,log_retention_class,log_retention_days)
			SELECT ?,?,COALESCE(MAX(number),0)+1,?,'success',?,?,1,?,?,?,'host','execute','account','fixture',?,?,?,'r30',30 FROM runs WHERE team=?`,
			t.team, id, pipeline, body, id, sha, provenance.SHA(), string(repo), finished.UnixNano(), finished.UnixNano(), finished.UnixNano(), t.team)
		return err
	})
}

// TestOnlySeedNode inserts a finished node with outcome into an existing run,
// recording whether it ran on a trusted host.
func (t *Tenant) TestOnlySeedNode(ctx context.Context, runID, nodeID, outcome string, trustedHost bool) error {
	return t.s.inTx(ctx, func(tx *storeTx) error {
		_, err := tx.execContext(ctx, `INSERT INTO nodes(team,run_id,node_id,status,outcome,finished_at,spec_json,execution_json,trusted_host) VALUES (?,?,?,'done',?,1,?,?,?)`,
			t.team, runID, nodeID, outcome, []byte(`{"id":"`+nodeID+`"}`), []byte(`{}`), boolInt(trustedHost))
		return err
	})
}

// ExecRawForTest runs statement against the database without opening it as a
// store, so the store's own open cannot upgrade or refuse it first.
func ExecRawForTest(ctx context.Context, dialect Dialect, target, statement string) (err error) {
	db, err := rawDBForTest(dialect, target)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	_, err = db.ExecContext(ctx, statement)
	return err
}

func rawDBForTest(dialect Dialect, target string) (*sql.DB, error) {
	if dialect == DialectPostgres {
		cfg, err := postgresConfig(target)
		if err != nil {
			return nil, err
		}
		return stdlib.OpenDB(*cfg), nil
	}
	return sql.Open("sqlite", sqliteDSN(target))
}

// SeedInvitationEmailsForTest records n invitation emails the account sent at at, each to its own address.
func SeedInvitationEmailsForTest(t testing.TB, st *Store, accountID string, n int, at time.Time) {
	t.Helper()
	for i := range n {
		address := fmt.Sprintf("seed-%s-%d@example.com", accountID, i)
		for kind, key := range map[string]string{invitationEmailsPerAccount.kind: accountID, invitationEmailsPerRecipient.kind: address} {
			if _, err := st.exec(t.Context(), `INSERT INTO limit_events (kind, digest, at) VALUES (?, ?, ?)`,
				kind, limitKeyDigest(key), at.UTC().UnixNano()); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func RewindToSchema58ForTest(t testing.TB, st *Store) {
	t.Helper()
	for _, ddl := range []string{"DROP INDEX idx_runs_active_concurrency", "ALTER TABLE runs DROP COLUMN concurrency_ref", "ALTER TABLE runs DROP COLUMN concurrency_repository", "UPDATE sparkwing_schema_version SET version=58, baseline_digest='" + schema58Digest + "'"} {
		if _, err := st.DB().ExecContext(t.Context(), ddl); err != nil {
			t.Fatal(err)
		}
	}
}

// SchemaTablesForTest returns the persisted table names, split by whether PostgreSQL stores them too.
func SchemaTablesForTest() (shared, sqliteOnly []string) {
	for _, table := range schemaTables {
		if table.SQLiteOnly {
			sqliteOnly = append(sqliteOnly, table.Name)
		} else {
			shared = append(shared, table.Name)
		}
	}
	return shared, sqliteOnly
}

// PostgresBaselineTablesForTest returns the tables the PostgreSQL baseline schema creates.
func PostgresBaselineTablesForTest() []string {
	var tables []string
	for _, match := range regexp.MustCompile(`(?m)^CREATE TABLE (\w+)`).FindAllStringSubmatch(schemaForDialect(schemaNeutral, DialectPostgres), -1) {
		tables = append(tables, match[1])
	}
	return tables
}

// ClaimTeamInvitationForTest claims one daily team invitation for each key, in the order given, in one transaction
// at the store's clock. A refusal reports the count that refused it.
func (s *Store) ClaimTeamInvitationForTest(ctx context.Context, keys ...string) (used int, ok bool, err error) {
	claims := make([]limitClaim, len(keys))
	for i, key := range keys {
		claims[i] = limitClaim{teamInvitationsPerDay, key}
	}
	return s.claimLimitForTest(ctx, claims...)
}

// TeamInvitationLockForTest names the advisory lock a team invitation claim takes for key on PostgreSQL.
func TeamInvitationLockForTest(key string) string {
	return "limit:" + teamInvitationsPerDay.kind + ":" + limitKeyDigest(key)
}

// ClaimUndeclaredLimitForTest claims an event under a limit missing from the declared list.
func (s *Store) ClaimUndeclaredLimitForTest(ctx context.Context, key string) (used int, ok bool, err error) {
	return s.claimLimitForTest(ctx, limitClaim{windowLimit{kind: "undeclared", limit: 1, window: time.Hour}, key})
}

func (s *Store) claimLimitForTest(ctx context.Context, claims ...limitClaim) (used int, ok bool, err error) {
	err = s.inTx(ctx, func(tx *storeTx) error {
		_, refused, err := claimWindowLimitsTx(ctx, tx, claims...)
		if refused != nil {
			used = refused.usage.count
		}
		ok = err == nil && refused == nil
		return err
	})
	return used, ok, err
}

// InvitationEmailAccountLockForTest names the advisory lock an email claim takes for accountID on PostgreSQL.
func InvitationEmailAccountLockForTest(accountID string) string {
	return "limit:" + invitationEmailsPerAccount.kind + ":" + limitKeyDigest(accountID)
}

// WindowLimitKindsForTest lists the kind of every declared window limit.
func WindowLimitKindsForTest() []string {
	kinds := make([]string, len(windowLimits))
	for i, l := range windowLimits {
		kinds[i] = l.kind
	}
	return kinds
}

// SeedLimitEventsForTest records n events for key under kind at at.
func SeedLimitEventsForTest(t testing.TB, st *Store, kind, key string, n int, at time.Time) {
	t.Helper()
	for range n {
		if _, err := st.exec(t.Context(), `INSERT INTO limit_events (kind, digest, at) VALUES (?, ?, ?)`,
			kind, limitKeyDigest(key), at.UTC().UnixNano()); err != nil {
			t.Fatal(err)
		}
	}
}

// ExpiredUnitsForTest returns the reaper's candidates as team/run/node/kind, in the order it reaps them.
func (o *Operator) ExpiredUnitsForTest(ctx context.Context, limit int) ([]string, error) {
	units, err := o.expiredUnits(ctx, limit)
	out := make([]string, 0, len(units))
	for _, unit := range units {
		out = append(out, fmt.Sprintf("%s/%s/%s/%s", unit.team, unit.ref.RunID, unit.ref.NodeID, unit.kind))
	}
	return out, err
}

// ControllerRunsPageForTest returns one page of the runs ReconcileControllerRuns visits, as team/id, without
// reconciling them.
func (o *Operator) ControllerRunsPageForTest(ctx context.Context, after string, limit int) ([]string, error) {
	return teamIDsForTest(ctx, o.s, o.controllerRunsPage(), after, limit)
}

// UnawaitedChildrenForTest returns the child runs the reaper's sweep would cancel, as team/id, in sweep order.
func (o *Operator) UnawaitedChildrenForTest(ctx context.Context, limit int) ([]string, error) {
	return teamIDsForTest(ctx, o.s, `SELECT team,id FROM (`+o.unawaitedChildrenQuery()+`) AS sweep ORDER BY team,id`, limit)
}

func teamIDsForTest(ctx context.Context, s *Store, query string, args ...any) ([]string, error) {
	rows, err := s.query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	var out []string
	for rows.Next() {
		var team, id string
		if err := rows.Scan(&team, &id); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		out = append(out, team+"/"+id)
	}
	return out, errors.Join(rows.Err(), rows.Close())
}

// LiveRunPlansForTest returns the plan of each once-a-second live-run read, keyed by name, under the store's own
// planner settings and statistics.
func LiveRunPlansForTest(t *testing.T, s *Store, team string) map[string]string {
	t.Helper()
	now := time.Now().UnixNano()
	reads := map[string]struct {
		query string
		args  []any
	}{
		"reconcile page":     {s.AsOperator().controllerRunsPage(), []any{"", 100}},
		"expired triggers":   {reaperCandidateSQL(s.dialect, reaperClockQuery+expiredTriggersQuery), []any{now}},
		"execution activity": {executionActivitySQL(s.dialect), []any{team, team, team, now, team, now, team, now, team, now, team}},
		"unawaited children": {s.AsOperator().unawaitedChildrenQuery(), []any{100}},
	}
	explain := `EXPLAIN QUERY PLAN `
	if s.dialect == DialectPostgres {
		explain = `EXPLAIN `
	}
	conn, err := s.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	plans := map[string]string{}
	for name, read := range reads {
		plans[name] = explainLines(t, conn, explain+rewritePh(s.dialect, read.query), read.args...)
	}
	return plans
}

// RunPageIDPlansForTest returns the plan of the run page's id query for each named selection, under the store's own
// planner settings and statistics.
func RunPageIDPlansForTest(t *testing.T, s *Store, team string, queries map[string]RunPageQuery) map[string]string {
	t.Helper()
	explain := `EXPLAIN QUERY PLAN `
	if s.dialect == DialectPostgres {
		explain = `EXPLAIN `
	}
	conn, err := s.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	plans := map[string]string{}
	for name, q := range queries {
		where, args := runPageWhere(s.dialect, q)
		args = append([]any{team, q.After, q.Through}, append(args, q.Limit+1)...)
		plans[name] = explainLines(t, conn, explain+rewritePh(s.dialect, runPageQuerySQL(s.dialect, q, where, "id")), args...)
	}
	return plans
}

// AnalyzeForTest refreshes planner statistics on the store's own connection, so its next plans use them.
func AnalyzeForTest(t *testing.T, s *Store) {
	t.Helper()
	if _, err := s.db.ExecContext(t.Context(), `ANALYZE`); err != nil {
		t.Fatal(err)
	}
}

// RunPageIDQueryForTest returns the run page id SQL the store sends for q.
func RunPageIDQueryForTest(s *Store, q RunPageQuery) string {
	where, _ := runPageWhere(s.dialect, q)
	return runPageQuerySQL(s.dialect, q, where, "id")
}

// AddNewerRunOnBranchForTest stores a run finished now beside id on its pipeline and branch, so id falls outside
// the keep floor.
func AddNewerRunOnBranchForTest(t *testing.T, s *Store, team Team, id string) {
	t.Helper()
	addNewerRunOnBranch(t, s, team, id)
}

// RetireExpiredRunsForTest marks every expired run and drives each to deletion, returning how many runs went.
func RetireExpiredRunsForTest(t *testing.T, s *Store) (int, error) {
	t.Helper()
	runs, _, err := retireExpiredRuns(t, s, nil)
	return runs, err
}

// RunKeepReasonsForTest lists why retention keeps a run.
func RunKeepReasonsForTest(t testing.TB, s *Store, team Team, id string) []string {
	t.Helper()
	var reasons []string
	if err := s.inTx(t.Context(), func(tx *storeTx) error {
		var err error
		reasons, err = runKeepReasonsTx(t.Context(), tx, team, id, tx.now(t.Context()))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return reasons
}

// RetirementMarkPageForTest and RetirementScanLimitForTest are how many runs one marking query and one marking pass
// for a team may read.
const (
	RetirementMarkPageForTest  = retireMarkPage
	RetirementScanLimitForTest = retireScanLimit
)

// RetirementCandidatesForTest runs one marking query for team from the start of its history, returning each run it
// read and whether the run was flagged as marked or kept.
func RetirementCandidatesForTest(ctx context.Context, st *Store, team Team, cutoff time.Time) (map[string]bool, error) {
	out := map[string]bool{}
	err := st.inTx(ctx, func(tx *storeTx) error {
		rows, err := tx.queryContext(ctx, retentionCandidateSQL, team, int64(math.MinInt64), int64(math.MinInt64), int64(math.MinInt64), "", cutoff.UnixNano(), retireMarkPage)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			var finished, skip int64
			if err := rows.Scan(&id, &finished, &skip); err != nil {
				return errors.Join(err, rows.Close())
			}
			out[id] = skip != 0
		}
		return errors.Join(rows.Err(), rows.Close())
	})
	return out, err
}

// RetirementCursorForTest reports where the next marking pass for team resumes, and whether it starts over.
func RetirementCursorForTest(st *Store, team Team) (finished int64, id string, fromStart bool) {
	st.retirement.mu.Lock()
	defer st.retirement.mu.Unlock()
	at, ok := st.retirement.cursors[team]
	return at.finished, at.id, !ok
}

// RetirementCandidatePlanForTest runs one marking query for team from the keyset position after, under EXPLAIN
// ANALYZE on PostgreSQL, which reports the rows each scan read, and under EXPLAIN QUERY PLAN on SQLite.
func RetirementCandidatePlanForTest(t *testing.T, s *Store, team Team, afterFinished int64, afterID string, cutoff time.Time) string {
	t.Helper()
	explain := `EXPLAIN QUERY PLAN `
	if s.dialect == DialectPostgres {
		explain = `EXPLAIN (ANALYZE, COSTS OFF, TIMING OFF) `
	}
	conn, err := s.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	return explainLines(t, conn, explain+rewritePh(s.dialect, retentionCandidateSQL), team, afterFinished, afterFinished, afterFinished, afterID, cutoff.UnixNano(), retireMarkPage)
}
