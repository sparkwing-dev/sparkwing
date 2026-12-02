package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/stdlib"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

var queryHookDriverSequence atomic.Uint64

// OpenQueryHookPostgresForTest opens a second store on dsn whose every
// statement first passes through beforeQuery on the issuing goroutine.
func OpenQueryHookPostgresForTest(t testing.TB, dsn string, beforeQuery func(string)) *Store {
	t.Helper()
	cfg, err := postgresConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	name := stdlib.RegisterConnConfig(cfg)
	t.Cleanup(func() { stdlib.UnregisterConnConfig(name) })
	driverName := fmt.Sprintf("sparkwing_query_hook_pgx_%d", queryHookDriverSequence.Add(1))
	sql.Register(driverName, queryHookDriver{base: stdlib.GetDefaultDriver(), hook: beforeQuery})
	st, err := openSQL(t.Context(), driverName, name, DialectPostgres, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// ResolveLockedAuthorityForTest resolves ref with its ancestry locks in one write transaction.
func (s *Store) ResolveLockedAuthorityForTest(ctx context.Context, ref capability.AuthorityRef) error {
	return s.inTx(ctx, func(tx *storeTx) error {
		_, err := tx.ResolveAuthority(ctx, ref)
		return err
	})
}

// HoldResolvedAuthorityForTest resolves ref with its ancestry locks, then
// calls held with the transaction's backend pid before committing.
func (s *Store) HoldResolvedAuthorityForTest(ctx context.Context, ref capability.AuthorityRef, held func(pid int)) error {
	return s.inTxOnce(ctx, func(tx *storeTx) error {
		if _, err := tx.ResolveAuthority(ctx, ref); err != nil {
			return err
		}
		var pid int
		if err := tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
			return err
		}
		held(pid)
		return nil
	})
}

type queryHookDriver struct {
	base driver.Driver
	hook func(string)
}

func (d queryHookDriver) Open(name string) (driver.Conn, error) {
	conn, err := d.base.Open(name)
	if err != nil {
		return nil, err
	}
	return &queryHookConn{Conn: conn, hook: d.hook}, nil
}

// hack: forwarding pgx's optional interfaces keeps the store's driver behavior identical apart from the hook.
type queryHookConn struct {
	driver.Conn
	hook func(string)
}

func (c *queryHookConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.hook(query)
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func (c *queryHookConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.hook(query)
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func (c *queryHookConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	return c.Conn.(driver.ConnPrepareContext).PrepareContext(ctx, query)
}

func (c *queryHookConn) BeginTx(ctx context.Context, options driver.TxOptions) (driver.Tx, error) {
	return c.Conn.(driver.ConnBeginTx).BeginTx(ctx, options)
}

func (c *queryHookConn) CheckNamedValue(value *driver.NamedValue) error {
	return c.Conn.(driver.NamedValueChecker).CheckNamedValue(value)
}

func (c *queryHookConn) Ping(ctx context.Context) error {
	return c.Conn.(driver.Pinger).Ping(ctx)
}

func (c *queryHookConn) ResetSession(ctx context.Context) error {
	return c.Conn.(driver.SessionResetter).ResetSession(ctx)
}

// AuthorityFreeTablesForTest lists the tables a transaction may write while keeping verified authority.
func AuthorityFreeTablesForTest() []string { return slices.Clone(authorityFreeTables) }

// AuthorityInputTablesForTest lists the tables an authority verification reads.
func AuthorityInputTablesForTest() []string { return slices.Clone(authorityInputTables) }

// HoldKeptAuthorityForTest resolves ref with its ancestry locks, makes the authority-free write, calls held with
// the transaction's backend pid, then resolves ref again in the same transaction before committing.
func (s *Store) HoldKeptAuthorityForTest(ctx context.Context, ref capability.AuthorityRef, write string, held func(pid int)) error {
	return s.inTxOnce(ctx, func(tx *storeTx) error {
		if _, err := tx.ResolveAuthority(ctx, ref); err != nil {
			return err
		}
		if _, err := tx.execContext(ctx, write); err != nil {
			return err
		}
		var pid int
		if err := tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
			return err
		}
		held(pid)
		_, err := tx.ResolveAuthority(ctx, ref)
		return err
	})
}

// HoldRevocationForTest revokes target as actor in one transaction and calls held with that transaction's backend
// pid before it commits.
func (t *Tenant) HoldRevocationForTest(ctx context.Context, actor runstate.Actor, target capability.AuthorityRef, held func(pid int)) error {
	return t.s.inTxOnce(ctx, func(tx *storeTx) error {
		if err := t.revokeAuthorityTx(ctx, tx, actor, target); err != nil {
			return err
		}
		var pid int
		if err := tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
			return err
		}
		held(pid)
		return nil
	})
}

// LockThenResolveForTest locks ref's ancestry, calls between, then resolves ref in the same transaction.
func (s *Store) LockThenResolveForTest(ctx context.Context, ref capability.AuthorityRef, between func()) error {
	return s.inTxOnce(ctx, func(tx *storeTx) error {
		if err := tx.operator.lockAuthorityTx(ctx, tx, []capability.AuthorityRef{ref}); err != nil {
			return err
		}
		between()
		_, err := tx.ResolveAuthority(ctx, ref)
		return err
	})
}
