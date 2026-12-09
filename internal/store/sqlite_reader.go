package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

type sqliteReader struct{ pool *sql.DB }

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
	db, err := sql.Open(cachedSQLiteDriver, sqliteReaderDSN(path))
	if err != nil {
		return fmt.Errorf("open SQLite reader: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.PingContext(ctx); err != nil {
		return errors.Join(fmt.Errorf("open SQLite reader: %w", err), db.Close())
	}
	s.sqliteReader = &sqliteReader{pool: db}
	return nil
}

// safety: callers must accept the last commit while a write is in flight. Fences and
// reads that decide a write belong in its writer transaction.
func (s *Store) beginCommittedReadTx(ctx context.Context) (*storeTx, error) {
	if s.sqliteReader == nil {
		return s.beginSnapshotReadTx(ctx)
	}
	tx, err := s.sqliteReader.pool.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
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
