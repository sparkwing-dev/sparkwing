package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
)

func openStatementCachingDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open(cachedSQLiteDriver, sqliteDSN(filepath.Join(t.TempDir(), "cache.db")))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`CREATE TABLE item (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestStatementCacheReusesStatementsAcrossTransactions(t *testing.T) {
	db := openStatementCachingDB(t)
	ctx := context.Background()
	for i := range 3 {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO item (id, name) VALUES (?, ?)`, i, fmt.Sprint("item", i)); err != nil {
			t.Fatal(err)
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM item WHERE id <= ?`, i).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != i+1 {
			t.Fatalf("count after %d inserts = %d", i+1, count)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.Raw(func(raw any) error {
		cached := raw.(*statementCachingConn)
		if len(cached.statements) != 2 {
			t.Errorf("cached statements = %d, want the insert and count statements without DDL", len(cached.statements))
		}
		for query, statement := range cached.statements {
			if statement.busy {
				t.Errorf("statement %q stayed busy after its call", query)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStatementCacheSkipsDDLStatements(t *testing.T) {
	db := openStatementCachingDB(t)
	ctx := context.Background()
	ddl := []string{
		`-- leading comment
CREATE INDEX idx_item_name ON item(name)`,
		`/* block comment */ CREATE TABLE extra (id INTEGER PRIMARY KEY)`,
		`ALTER TABLE extra ADD COLUMN note TEXT`,
		`DROP TABLE extra`,
	}
	for _, query := range ddl {
		if _, err := db.ExecContext(ctx, query); err != nil {
			t.Fatalf("exec %q: %v", query, err)
		}
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.Raw(func(raw any) error {
		if got := len(raw.(*statementCachingConn).statements); got != 0 {
			t.Errorf("cached statements after DDL = %d, want 0", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStatementCacheGivesAnOpenCursorItsOwnStatement(t *testing.T) {
	db := openStatementCachingDB(t)
	ctx := context.Background()
	for i := range 3 {
		if _, err := db.ExecContext(ctx, `INSERT INTO item (id, name) VALUES (?, ?)`, i, fmt.Sprint("item", i)); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	const query = `SELECT id FROM item WHERE id >= ? ORDER BY id`
	outer, err := tx.QueryContext(ctx, query, 0)
	if err != nil {
		t.Fatal(err)
	}
	var seen []int
	for outer.Next() {
		var id int
		if err := outer.Scan(&id); err != nil {
			t.Fatal(err)
		}
		seen = append(seen, id)
		inner, err := tx.QueryContext(ctx, query, 2)
		if err != nil {
			t.Fatal(err)
		}
		var last int
		for inner.Next() {
			if err := inner.Scan(&last); err != nil {
				t.Fatal(err)
			}
		}
		if err := inner.Close(); err != nil {
			t.Fatal(err)
		}
		if last != 2 {
			t.Fatalf("inner query = %d, want 2", last)
		}
	}
	if err := outer.Err(); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(seen) != "[0 1 2]" {
		t.Fatalf("outer rows = %v, want every row despite the nested identical query", seen)
	}
}

func TestStatementCacheStopsGrowingAtItsBound(t *testing.T) {
	db := openStatementCachingDB(t)
	ctx := context.Background()
	for i := range maxCachedStatements + 10 {
		var n int
		if err := db.QueryRowContext(ctx, fmt.Sprintf(`SELECT %d`, i)).Scan(&n); err != nil || n != i {
			t.Fatalf("SELECT %d = %d, %v", i, n, err)
		}
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.Raw(func(raw any) error {
		if got := len(raw.(*statementCachingConn).statements); got > maxCachedStatements {
			t.Errorf("cached statements = %d, past the bound %d", got, maxCachedStatements)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStatementCacheAdmitsHotStatementAfterFull(t *testing.T) {
	db := openStatementCachingDB(t)
	ctx := context.Background()
	for i := range maxCachedStatements {
		var n int
		if err := db.QueryRowContext(ctx, fmt.Sprintf(`SELECT %d`, i)).Scan(&n); err != nil || n != i {
			t.Fatalf("SELECT %d = %d, %v", i, n, err)
		}
	}
	const hot = `SELECT 999999`
	var n int
	if err := db.QueryRowContext(ctx, hot).Scan(&n); err != nil || n != 999999 {
		t.Fatalf("hot query = %d, %v", n, err)
	}

	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var firstEntry *cachedStatement
	if err := conn.Raw(func(raw any) error {
		cached := raw.(*statementCachingConn)
		if got := len(cached.statements); got != maxCachedStatements {
			t.Fatalf("cached statements = %d, want %d", got, maxCachedStatements)
		}
		firstEntry = cached.statements[hot]
		if firstEntry == nil {
			t.Fatalf("hot statement was not admitted after cache filled")
		}
		if _, evicted := cached.statements[`SELECT 0`]; evicted {
			t.Fatalf("least-recently-used idle statement was not evicted")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := conn.QueryRowContext(ctx, hot).Scan(&n); err != nil || n != 999999 {
		t.Fatalf("second hot query = %d, %v", n, err)
	}
	if err := conn.Raw(func(raw any) error {
		cached := raw.(*statementCachingConn)
		if cached.statements[hot] != firstEntry {
			t.Fatalf("hot statement was re-prepared instead of reused")
		}
		if cached.head != firstEntry {
			t.Fatalf("hot statement was not promoted to most recently used")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStatementCacheNeverEvictsBusyStatement(t *testing.T) {
	db := openStatementCachingDB(t)
	ctx := context.Background()
	for i := range 3 {
		if _, err := db.ExecContext(ctx, `INSERT INTO item (id, name) VALUES (?, ?)`, i, fmt.Sprint("item", i)); err != nil {
			t.Fatal(err)
		}
	}
	const lruQuery = `SELECT id FROM item ORDER BY id`
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, lruQuery)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatalf("expected first row from busy cursor, err=%v", rows.Err())
	}
	var first int
	if err := rows.Scan(&first); err != nil || first != 0 {
		t.Fatalf("first row = %d, %v", first, err)
	}

	for i := range maxCachedStatements {
		var n int
		if err := tx.QueryRowContext(ctx, fmt.Sprintf(`SELECT %d`, i)).Scan(&n); err != nil || n != i {
			t.Fatalf("SELECT %d = %d, %v", i, n, err)
		}
	}

	seen := []int{first}
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		seen = append(seen, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(seen) != "[0 1 2]" {
		t.Fatalf("busy cursor rows = %v, want [0 1 2]", seen)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}

	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.Raw(func(raw any) error {
		cached := raw.(*statementCachingConn)
		if got := len(cached.statements); got != maxCachedStatements {
			t.Errorf("cached statements = %d, want %d", got, maxCachedStatements)
		}
		entry, ok := cached.statements[lruQuery]
		if !ok {
			t.Errorf("busy least-recently-used statement was evicted")
		} else if entry.busy {
			t.Errorf("busy statement stayed marked busy after cursor close")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStatementCacheRunsUncachedWhenEveryEntryIsBusy(t *testing.T) {
	db := openStatementCachingDB(t)
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()

	cursors := make([]*sql.Rows, 0, maxCachedStatements)
	defer func() {
		for _, r := range cursors {
			_ = r.Close()
		}
	}()
	for i := range maxCachedStatements {
		r, err := tx.QueryContext(ctx, fmt.Sprintf(`SELECT %d`, i))
		if err != nil {
			t.Fatalf("open cursor %d: %v", i, err)
		}
		if !r.Next() {
			t.Fatalf("cursor %d returned no row: %v", i, r.Err())
		}
		cursors = append(cursors, r)
	}

	const overflow = `SELECT 999998`
	var n int
	if err := tx.QueryRowContext(ctx, overflow).Scan(&n); err != nil || n != 999998 {
		t.Fatalf("overflow query = %d, %v", n, err)
	}
	for i, r := range cursors {
		var got int
		if err := r.Scan(&got); err != nil || got != i {
			t.Fatalf("cursor %d scan = %d, %v", i, got, err)
		}
		if err := r.Close(); err != nil {
			t.Fatalf("cursor %d close: %v", i, err)
		}
	}
	cursors = nil
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}

	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.Raw(func(raw any) error {
		cached := raw.(*statementCachingConn)
		if got := len(cached.statements); got != maxCachedStatements {
			t.Errorf("cached statements = %d, want %d", got, maxCachedStatements)
		}
		if _, ok := cached.statements[overflow]; ok {
			t.Errorf("overflow statement should not have evicted a busy statement")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
