package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

func TestUniqueViolationReadsDriverCodesNotMessages(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(t.Context(), `
CREATE TABLE uniq (x TEXT UNIQUE);
CREATE TABLE text_key (id TEXT PRIMARY KEY);
CREATE TABLE integer_key (id INTEGER PRIMARY KEY);
CREATE TABLE no_rowid (a TEXT, b TEXT, PRIMARY KEY (a, b)) WITHOUT ROWID;
CREATE TABLE plain (x TEXT);
CREATE TABLE checked (x TEXT NOT NULL CHECK (x <> 'unique constraint'));`); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		statement string
		code      int
		want      bool
	}{
		"unique column":       {`INSERT INTO uniq VALUES ('a'), ('a')`, sqlite3.SQLITE_CONSTRAINT_UNIQUE, true},
		"text primary key":    {`INSERT INTO text_key VALUES ('a'), ('a')`, sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY, true},
		"integer primary key": {`INSERT INTO integer_key VALUES (1), (1)`, sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY, true},
		"without rowid":       {`INSERT INTO no_rowid VALUES ('a', 'b'), ('a', 'b')`, sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY, true},
		"rowid":               {`INSERT INTO plain (rowid, x) VALUES (1, 'a'), (1, 'b')`, sqlite3.SQLITE_CONSTRAINT_ROWID, true},
		"check":               {`INSERT INTO checked VALUES ('unique constraint')`, sqlite3.SQLITE_CONSTRAINT_CHECK, false},
		"not null":            {`INSERT INTO checked VALUES (NULL)`, sqlite3.SQLITE_CONSTRAINT_NOTNULL, false},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := db.ExecContext(t.Context(), tc.statement)
			var failure *sqlite.Error
			if !errors.As(err, &failure) || failure.Code() != tc.code {
				t.Fatalf("driver error = %v, want extended code %d", err, tc.code)
			}
			if got := isUniqueViolation(fmt.Errorf("write: %w", err)); got != tc.want {
				t.Fatalf("isUniqueViolation(%v) = %t, want %t", err, got, tc.want)
			}
		})
	}
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"postgres unique violation":  {&pgconn.PgError{Code: "23505"}, true},
		"postgres foreign key":       {&pgconn.PgError{Code: "23503", Message: "duplicate key value"}, false},
		"text quoted from a message": {errors.New("UNIQUE constraint failed: duplicate key value"), false},
		"no error":                   {nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := isUniqueViolation(tc.err); got != tc.want {
				t.Fatalf("isUniqueViolation(%v) = %t, want %t", tc.err, got, tc.want)
			}
		})
	}
}

func TestPostgresUniqueViolationIsReadFromTheDriverError(t *testing.T) {
	dsn := os.Getenv("SPARKWING_TEST_PG_URL")
	if dsn == "" {
		if os.Getenv("SPARKWING_REQUIRE_PG") != "" {
			t.Fatal("SPARKWING_REQUIRE_PG is set, so SPARKWING_TEST_PG_URL must name a reachable Postgres")
		}
		t.Skip("SPARKWING_TEST_PG_URL not set; skipping the Postgres dialect")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(t.Context(), `
CREATE TEMP TABLE uniq (x TEXT UNIQUE);
CREATE TEMP TABLE keyed (id TEXT PRIMARY KEY);
CREATE TEMP TABLE checked (x TEXT NOT NULL CONSTRAINT "duplicate key value" CHECK (x <> 'a'));`); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		statement string
		want      bool
	}{
		"unique column": {`INSERT INTO uniq VALUES ('a'), ('a')`, true},
		"primary key":   {`INSERT INTO keyed VALUES ('a'), ('a')`, true},
		"check":         {`INSERT INTO checked VALUES ('a')`, false},
		"not null":      {`INSERT INTO checked VALUES (NULL)`, false},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := db.ExecContext(t.Context(), tc.statement)
			if err == nil {
				t.Fatal("the statement was accepted, want a constraint refusal")
			}
			if got := isUniqueViolation(fmt.Errorf("write: %w", err)); got != tc.want {
				t.Fatalf("isUniqueViolation(%v) = %t, want %t", err, got, tc.want)
			}
		})
	}
}
