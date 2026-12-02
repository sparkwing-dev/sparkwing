package teststore

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/store"
)

// PostgresT is the part of testing.TB a Postgres schema fixture uses.
type PostgresT interface {
	T
	Name() string
	Skip(args ...any)
	Errorf(format string, args ...any)
}

// OpenPostgresSchema opens a store in a schema of its own on the Postgres server SPARKWING_TEST_PG_URL names,
// closed and dropped when the test ends. Without a server it skips the test, unless SPARKWING_REQUIRE_PG is set,
// when it fails, so a run that requires Postgres cannot pass by skipping.
func OpenPostgresSchema(t PostgresT, opts ...store.Option) *store.Store {
	t.Helper()
	base := os.Getenv("SPARKWING_TEST_PG_URL")
	if strings.TrimSpace(base) == "" {
		if os.Getenv("SPARKWING_REQUIRE_PG") != "" {
			t.Fatal("SPARKWING_REQUIRE_PG is set, so SPARKWING_TEST_PG_URL must name a reachable Postgres")
		}
		t.Skip("SPARKWING_TEST_PG_URL not set; skipping the Postgres dialect")
	}
	schema := "cw_" + strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			return r
		}
		if r >= 'A' && r <= 'Z' {
			return r + 32
		}
		return '_'
	}, t.Name())
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	admin, err := OpenPostgres(t, ctx, base)
	if err != nil {
		t.Fatal("open postgres: ", err)
	}
	_, err = Exec(ctx, admin, `CREATE SCHEMA IF NOT EXISTS `+schema)
	if err := errors.Join(err, admin.Close()); err != nil {
		t.Fatal("create schema ", schema, ": ", err)
	}
	t.Cleanup(func() {
		cleanup, err := OpenPostgres(t, context.Background(), base)
		if err != nil {
			t.Errorf("open postgres to drop schema %s: %v", schema, err)
			return
		}
		_, err = Exec(context.Background(), cleanup, `DROP SCHEMA IF EXISTS `+schema+` CASCADE`)
		if err := errors.Join(err, cleanup.Close()); err != nil {
			t.Errorf("drop schema %s: %v", schema, err)
		}
	})
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	st, err := OpenPostgres(t, ctx, base+sep+"search_path="+schema, opts...)
	if err != nil {
		t.Fatal("open postgres schema ", schema, ": ", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close postgres schema %s: %v", schema, err)
		}
	})
	return st
}
