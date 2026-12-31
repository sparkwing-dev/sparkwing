package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

type sqliteReader struct {
	pool   *sql.DB
	claims *sql.DB
}

func sqliteReaderDSN(path string) string {
	return sqliteBusyDSN(path) + "&mode=ro&_pragma=query_only(on)"
}

func (s *Store) openSQLiteReader(ctx context.Context, path string) error {
	var mode string
	if err := s.db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil {
		return fmt.Errorf("read SQLite journal mode: %w", err)
	}
	if !strings.EqualFold(mode, "wal") {
		return nil
	}
	pool, err := openSQLiteReadPool(path)
	if err != nil {
		return err
	}
	if err := pool.PingContext(ctx); err != nil {
		return errors.Join(fmt.Errorf("open SQLite reader: %w", err), pool.Close())
	}
	claims, err := openSQLiteReadPool(path)
	if err != nil {
		return errors.Join(err, pool.Close())
	}
	s.sqliteReader = &sqliteReader{pool: pool, claims: claims}
	return nil
}

func openSQLiteReadPool(path string) (*sql.DB, error) {
	db, err := sql.Open(cachedSQLiteDriver, sqliteReaderDSN(path))
	if err != nil {
		return nil, fmt.Errorf("open SQLite reader: %w", err)
	}
	configurePool(db, DialectSQLite)
	return db, nil
}

func (s *Store) beginClaimSearchTx(ctx context.Context) (*storeTx, error) {
	if s.sqliteReader == nil {
		return s.beginSnapshotReadTx(ctx)
	}
	return s.beginSQLiteReadTx(ctx, s.sqliteReader.claims)
}

// safety: callers must accept the last commit while a write is in flight. Fences and
// reads that decide a write belong in its writer transaction.
func (s *Store) beginCommittedReadTx(ctx context.Context) (*storeTx, error) {
	if s.sqliteReader == nil {
		return s.beginSnapshotReadTx(ctx)
	}
	return s.beginSQLiteReadTx(ctx, s.sqliteReader.pool)
}

func (s *Store) beginSQLiteReadTx(ctx context.Context, pool *sql.DB) (*storeTx, error) {
	tx, err := pool.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	return s.snapshotTx(ctx, tx, true)
}

func (s *Store) queryCommittedRow(ctx context.Context, query string, args ...any) rowScanner {
	if s.sqliteReader == nil {
		return s.queryRow(ctx, query, args...)
	}
	return s.sqliteReader.pool.QueryRowContext(ctx, query, args...)
}
