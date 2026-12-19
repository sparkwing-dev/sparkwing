package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
)

// Dialect identifies the SQL flavor a Store is backed by. The Store
// type itself is dialect-agnostic; methods branch on Dialect at the
// handful of points where SQLite and Postgres syntax diverge
// (placeholders, upsert clauses, row-level locks). Most query strings
// are otherwise identical between the two.
type Dialect int

const (
	// DialectSQLite is the modernc.org/sqlite-backed dialect: single
	// writer serialized at the database level, `?` placeholders,
	// INSERT OR REPLACE upserts.
	DialectSQLite Dialect = iota
	// DialectPostgres is the pgx/stdlib-backed dialect: multi-writer,
	// `$N` placeholders, ON CONFLICT upserts, explicit FOR UPDATE
	// SKIP LOCKED on hot claim paths.
	DialectPostgres
)

// String returns a short stable name suitable for test subtest names
// and log fields.
func (d Dialect) String() string {
	switch d {
	case DialectSQLite:
		return "sqlite"
	case DialectPostgres:
		return "postgres"
	default:
		return "unknown"
	}
}

// safety: SQLite's variadic max() is a scalar function; Postgres spells that
// GREATEST and reserves max for an aggregate, which no WHERE clause accepts.
func (s *Store) greatest() string {
	if s.dialect == DialectPostgres {
		return "GREATEST"
	}
	return "max"
}

func rewritePh(dialect Dialect, q string) string {
	if dialect != DialectPostgres {
		return q
	}
	var b strings.Builder
	b.Grow(len(q) + 8)
	inStr := false
	n := 0
	for i := 0; i < len(q); i++ {
		c := q[i]
		if c == '\'' {
			inStr = !inStr
			b.WriteByte(c)
			continue
		}
		if c == '?' && !inStr {
			n++
			b.WriteByte('$')
			b.WriteString(itoa(n))
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

type sqlRunner interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
	BeginTx(context.Context, *sql.TxOptions) (*sql.Tx, error)
}

func (s *Store) sqlRunner() sqlRunner {
	if s.conn != nil {
		return s.conn
	}
	return s.db
}

func (s *Store) exec(ctx context.Context, q string, args ...any) (sql.Result, error) {
	var result sql.Result
	err := s.inTx(ctx, func(tx *storeTx) (err error) {
		result, err = tx.execContext(ctx, q, args...)
		return err
	})
	return result, err
}

func (s *Store) query(ctx context.Context, q string, args ...any) (rowCursor, error) {
	if err := refuseLedgerWrite(q); err != nil {
		return nil, err
	}
	return s.sqlRunner().QueryContext(ctx, rewritePh(s.dialect, q), args...)
}

func (s *Store) queryNoCtx(q string, args ...any) (rowCursor, error) {
	return s.query(context.Background(), q, args...)
}

func (s *Store) queryRow(ctx context.Context, q string, args ...any) rowScanner {
	if err := refuseLedgerWrite(q); err != nil {
		return refusedLedgerRow{err}
	}
	return s.sqlRunner().QueryRowContext(ctx, rewritePh(s.dialect, q), args...)
}

type storeTx struct {
	renewedControllerPlan bool
	retryGateGroup        bool
	ctx                   context.Context
	operator              *Operator
	authorityLocks        []rowLock
	workLocks             []storeLockKey
	claimQueueLocked      bool
	ledgerLocked          bool
	ledgerTeams           []Team
	insertedAuthorities   []capability.AuthorityRef
	finishedLocalSecrets  []localSecretKey
	cancelledRuns         []runCancellationNotice
	changedRuns           []runCancellationKey
	changedLogs           []runCancellationKey
	revoked               bool
	appAdmission          *GitHubAppAdmission
	scheduleAdmission     *scheduleAdmission
	unpricedDemand        *UnitDemand
	expiredClaimant       string
	// safety: only read-only multi-run reads set listing; there a run whose sealed arguments
	// cannot be opened shows unavailable values instead of failing every other run.
	listing       bool
	clock         func(context.Context) (time.Time, error)
	err           error
	cancelingTeam Team
	tx            *sql.Tx
	dialect       Dialect
	store         *Store
	groupWaits    map[UnitRef]groupWaitObservation
	claimCapacity *claimCapacitySearch
	snapshotRead  bool
	rowsOpen      bool
	wrote         bool
	rotatingRoot  *capability.Capability
	createdTeam   *TeamInfo
	// safety: an operator team-admin origin may provision only this team and account.
	operatorTeamAdmin *TeamInfo
	blobIO            *blobIO
	matchingRuns      map[matchingRunKey]*matchingRun
	verifiedAuthority map[authorityMemoKey]verifiedAuthority
	// safety: set only by snapshotTx for a real read snapshot. Callers may set snapshotRead on a copy of a
	// write transaction, whose unlocked reads must never reach that transaction's remembered authority.
	fixedSnapshot bool
}

func (s *Store) now() time.Time {
	if s.clock != nil {
		return s.clock().UTC()
	}
	return time.Now().UTC()
}

// Read-only decisions may never commit, so clock failure must refuse construction.
func (s *Store) snapshotTx(ctx context.Context, raw *sql.Tx, read bool) (*storeTx, error) {
	return s.snapshotTxAt(ctx, raw, read, time.Time{})
}

func (s *Store) snapshotTxAt(ctx context.Context, raw *sql.Tx, read bool, now time.Time) (*storeTx, error) {
	t := &storeTx{ctx: ctx, operator: &Operator{s: s}, tx: raw, dialect: s.dialect, store: s, snapshotRead: read, fixedSnapshot: read}
	if read && s.dialect == DialectSQLite {
		// SQLite establishes its snapshot on the first table read.
		var version int
		if err := t.QueryRowContext(ctx, `SELECT COUNT(*) FROM sparkwing_schema_version`).Scan(&version); err != nil {
			return nil, errors.Join(err, t.Rollback())
		}
	}
	if now.IsZero() {
		var err error
		now, err = t.readClock(ctx)
		if err != nil {
			return nil, errors.Join(err, t.Rollback())
		}
	}
	t.clock = t.readClock
	if read {
		t.clock = func(context.Context) (time.Time, error) { return now, nil }
	}
	return t, nil
}

// safety: read snapshots stay fixed while write fences use fresh time; clock
// failure poisons SQL access and commit even if the caller ignores the time.
func (t *storeTx) now(ctx context.Context) time.Time {
	if t.checkCursor() != nil {
		return time.Time{}
	}
	now, err := t.clock(ctx)
	t.err = err
	return now
}

func (t *storeTx) readClock(ctx context.Context) (time.Time, error) {
	s := t.store
	if s.pinnedClock != nil {
		return s.pinnedClock().UTC(), nil
	}
	if s.dialect == DialectSQLite && s.clock != nil {
		return s.now(), nil
	}
	if s.wallClock != nil {
		return s.monotonic(s.wallClock().UTC()), nil
	}
	var ns int64
	if err := t.QueryRowContext(ctx, databaseTimeSQL(s.dialect)).Scan(&ns); err != nil {
		return time.Time{}, err
	}
	return s.monotonic(time.Unix(0, ns).UTC()), nil
}

// bug: time sync and VM resume step the wall clock backward, which would
// order a finish before its start. Controller time retains its high-water
// mark, including unsettled billing facts restored when the store opens.
func (s *Store) monotonic(now time.Time) time.Time {
	for {
		floor := s.clockFloor.Load()
		if now.UnixNano() <= floor {
			return time.Unix(0, floor).UTC()
		}
		if s.clockFloor.CompareAndSwap(floor, now.UnixNano()) {
			return now
		}
	}
}

// bug: reopening loses the in-memory floor while awards and charged compute survive.
func (o *Operator) restoreBillingClock(ctx context.Context) error {
	var floor int64
	if err := o.s.sqlRunner().QueryRowContext(ctx, `SELECT COALESCE(MAX(at),0) FROM (
 SELECT awarded_at AS at FROM billing_awards WHERE settled_at IS NULL
 UNION ALL
 SELECT CASE WHEN i.finished_at>i.charged_through THEN i.finished_at ELSE i.charged_through END AS at
 FROM billable_intervals i JOIN billing_awards a ON a.team=i.team AND a.reservation_id=i.reservation_id
 WHERE a.settled_at IS NULL
) billing_clock`).Scan(&floor); err != nil {
		return fmt.Errorf("restore billing clock: %w", err)
	}
	o.s.monotonic(time.Unix(0, floor).UTC())
	if floor > 0 && o.s.pinnedClock == nil {
		var wall time.Time
		switch {
		case o.s.clock != nil && o.s.dialect == DialectSQLite:
			wall = o.s.now()
		case o.s.wallClock != nil:
			wall = o.s.wallClock()
		default:
			var ns int64
			if err := o.s.sqlRunner().QueryRowContext(ctx, databaseTimeSQL(o.s.dialect)).Scan(&ns); err != nil {
				return fmt.Errorf("read restored billing clock skew: %w", err)
			}
			wall = time.Unix(0, ns)
		}
		if ahead := time.Unix(0, floor).Sub(wall); ahead > time.Minute {
			slog.WarnContext(ctx, "restored billing clock is ahead of wall time", "ahead_by", ahead, "billing_clock", time.Unix(0, floor).UTC(), "wall_time", wall.UTC())
		}
	}
	return nil
}

func databaseTimeSQL(d Dialect) string {
	if d == DialectPostgres {
		return `SELECT ` + postgresClockNS
	}
	return `SELECT CAST(strftime('%s','now') AS BIGINT)*1000000000+CAST(substr(strftime('%f','now'),4) AS BIGINT)*1000000`
}

const postgresClockNS = `(extract(epoch FROM clock_timestamp())*1000000000)::bigint`

func (s *Store) usesPostgresClock() bool {
	return s.dialect == DialectPostgres && s.pinnedClock == nil && s.wallClock == nil
}

// safety: materialize the row first, including any row locks, before sampling
// time. Fixed snapshots and injected clocks keep their existing sampling.
func (t *storeTx) queryRowWithClock(ctx context.Context, now *time.Time, q string, args ...any) rowScanner {
	if !t.store.usesPostgresClock() || t.fixedSnapshot {
		return clockedRow{row: t.QueryRowContext(ctx, q, args...), sample: func() error {
			*now = t.now(ctx)
			return t.err
		}}
	}
	var ns int64
	return clockedRow{
		row:   t.QueryRowContext(ctx, postgresRowWithClock(q), args...),
		extra: &ns,
		sample: func() error {
			*now = t.store.monotonic(time.Unix(0, ns).UTC())
			return nil
		},
	}
}

func postgresRowWithClock(q string) string {
	return `WITH clock_row AS MATERIALIZED (` + q + `) SELECT clock_row.*, ` + postgresClockNS + ` FROM clock_row`
}

type clockedRow struct {
	row    rowScanner
	extra  *int64
	sample func() error
}

func (r clockedRow) Scan(dest ...any) error {
	if r.extra != nil {
		dest = append(dest, r.extra)
	}
	if err := r.row.Scan(dest...); err != nil {
		return err
	}
	return r.sample()
}

func (s *Store) databaseNow(ctx context.Context) (time.Time, error) {
	tx, err := s.beginSnapshotReadTx(ctx)
	if err != nil {
		return time.Time{}, err
	}
	defer rollbackOrLog(tx)
	return tx.now(ctx), tx.err
}

// safety: Postgres takes a fresh snapshot per statement unless the isolation
// is named, so a write landing mid-read is counted by one statement and not
// another. SQLite is already one snapshot per transaction and its driver
// refuses the level, so it keeps the default.
func (s *Store) beginSnapshotReadTx(ctx context.Context) (*storeTx, error) {
	if s.dialect != DialectPostgres {
		return s.beginStoreTx(ctx, true)
	}
	tx, err := s.sqlRunner().BeginTx(ctx, &sql.TxOptions{
		Isolation: sql.LevelRepeatableRead,
		ReadOnly:  true,
	})
	if err != nil {
		return nil, err
	}
	return s.snapshotTx(ctx, tx, true)
}

var errControllerFenced = errors.New("controller superseded by promotion")

func (s *Store) beginTx(ctx context.Context) (*storeTx, error) {
	return s.beginStoreTx(ctx, false)
}

func (s *Store) beginStoreTx(ctx context.Context, read bool) (*storeTx, error) {
	tx, err := s.sqlRunner().BeginTx(ctx, &sql.TxOptions{ReadOnly: read})
	if err != nil {
		return nil, err
	}
	var now time.Time
	if s.controllerEpoch != 0 {
		var epoch int64
		var ns int64
		withClock := s.usesPostgresClock()
		if withClock {
			err = tx.QueryRowContext(ctx, postgresRowWithClock(controllerEpochLockSQL)).Scan(&epoch, &ns)
		} else {
			err = tx.QueryRowContext(ctx, controllerEpochLockSQL).Scan(&epoch)
		}
		if err != nil || epoch != s.controllerEpoch {
			fenced := err == nil || errors.Is(err, sql.ErrNoRows)
			err = errors.Join(err, rollbackTx(tx))
			if fenced {
				err = errors.Join(fmt.Errorf("controller epoch lost (promoted=%d, current=%d): %w", s.controllerEpoch, epoch, errControllerFenced), err)
				s.controllerFailStop(err)
			}
			return nil, err
		}
		if withClock {
			now = s.monotonic(time.Unix(0, ns).UTC())
		}
	}
	return s.snapshotTxAt(ctx, tx, read, now)
}

func (t *storeTx) Commit() error {
	if t.checkCursor() != nil {
		return errors.Join(t.err, t.Rollback())
	}
	tracked := t.wrote && t.dialect == DialectSQLite && t.store.controllerWrites.enabled.Load()
	if tracked {
		t.store.controllerWrites.pending.Add(1)
	}
	err := t.tx.Commit()
	if tracked {
		if err == nil {
			t.store.controllerWrites.committed.Add(1)
		}
		t.store.controllerWrites.pending.Add(-1)
	}
	if err != nil {
		// database/sql may finish its cancellation rollback before Commit observes it.
		if errors.Is(err, sql.ErrTxDone) && t.ctx != nil && t.ctx.Err() != nil {
			return t.ctx.Err()
		}
		return err
	}
	if t.wrote {
		t.store.commits.fire()
		if pass := quiescencePassFrom(t.ctx); pass != nil {
			if t.renewedControllerPlan && len(t.changedRuns) == 0 && !t.revoked {
				pass.renewals++
			} else {
				pass.retryNextTick()
			}
		}
	}
	t.store.runSignals.fire(t.changedRuns, t.changedLogs, t.revoked)
	for _, key := range t.finishedLocalSecrets {
		t.store.localSecrets.Delete(key)
	}
	return t.notifyRunCancellations()
}
func (t *storeTx) Rollback() error { return rollbackTx(t.tx) }

// safety: a query writes only through RETURNING, in any letter case. A missed write would leave a held claim
// asleep until its bound, or let remembered authority outlive the transaction's own change.
func (t *storeTx) noteReturningWrite(q string) {
	if !containsFold(q, "returning") {
		return
	}
	t.forgetAuthorityAfter(q)
	if t.store.commits.tracking.Load() || (t.dialect == DialectSQLite && t.store.controllerWrites.enabled.Load()) {
		t.wrote = true
	}
}

func containsFold(s, word string) bool {
	for i := 0; i+len(word) <= len(s); i++ {
		if strings.EqualFold(s[i:i+len(word)], word) {
			return true
		}
	}
	return false
}

// Cancellation may have already rolled back the transaction in database/sql.
func rollbackTx(tx *sql.Tx) error {
	err := tx.Rollback()
	if errors.Is(err, sql.ErrTxDone) {
		return nil
	}
	return err
}

var errOpenCursor = errors.New("store: SQL or clock read while a row cursor is open")

// pgx cannot multiplex statements on a transaction's connection; enforce this on SQLite too.
func (t *storeTx) checkCursor() error {
	if t.err == nil && t.rowsOpen {
		t.err = errOpenCursor
	}
	return t.err
}

func (t *storeTx) checkSQL(q string) error {
	if t.checkCursor() != nil {
		return t.err
	}
	return refuseLedgerWrite(q)
}

func (t *storeTx) Exec(q string, args ...any) (sql.Result, error) {
	return t.execContext(context.Background(), q, args...)
}

func (t *storeTx) execContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	if err := t.checkSQL(q); err != nil {
		return nil, err
	}
	t.wrote = true
	t.forgetAuthorityAfter(q)
	return t.tx.ExecContext(ctx, rewritePh(t.dialect, q), args...)
}

func (t *storeTx) queryContext(ctx context.Context, q string, args ...any) (rowCursor, error) {
	if err := t.checkSQL(q); err != nil {
		return nil, err
	}
	t.noteReturningWrite(q)
	rows, err := t.tx.QueryContext(ctx, rewritePh(t.dialect, q), args...)
	if err != nil {
		return nil, err
	}
	t.rowsOpen = true
	return &storeRows{Rows: rows, tx: t}, nil
}

func (t *storeTx) QueryRowContext(ctx context.Context, q string, args ...any) rowScanner {
	if err := t.checkSQL(q); err != nil {
		return refusedLedgerRow{err}
	}
	t.noteReturningWrite(q)
	row := t.tx.QueryRowContext(ctx, rewritePh(t.dialect, q), args...)
	t.rowsOpen = true
	return &storeRow{Row: row, tx: t}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [10]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

type rowCursor interface {
	Next() bool
	Scan(...any) error
	Err() error
	Close() error
}

type storeRows struct {
	*sql.Rows
	tx *storeTx
}

func (r *storeRows) Next() bool {
	more := r.Rows.Next()
	if !more {
		_ = r.Close()
	}
	return more
}

func (r *storeRows) Close() error {
	err := r.Rows.Close()
	if r.tx != nil {
		r.tx.rowsOpen = false
		r.tx = nil
	}
	return err
}

type storeRow struct {
	*sql.Row
	tx *storeTx
}

func (r *storeRow) Scan(dest ...any) error {
	err := r.Row.Scan(dest...)
	if r.tx != nil {
		r.tx.rowsOpen = false
		if r.tx.err != nil {
			err = r.tx.err
		}
		r.tx = nil
	}
	return err
}
