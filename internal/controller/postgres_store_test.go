package controller

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

// OpenPostgresTestStore opens a store in a schema of its own on the Postgres server
// SPARKWING_TEST_PG_URL names, dropped when the test ends, and skips the test when none is
// named unless SPARKWING_REQUIRE_PG is set.
func OpenPostgresTestStore(t *testing.T, opts ...store.Option) *store.Store {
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
	admin, err := teststore.OpenPostgres(t, ctx, base)
	if err != nil {
		t.Fatalf("open postgres: %v", err)
	}
	if _, err := teststore.Exec(ctx, admin, `CREATE SCHEMA IF NOT EXISTS `+schema); err != nil {
		_ = admin.Close()
		t.Fatalf("create schema %s: %v", schema, err)
	}
	_ = admin.Close()
	t.Cleanup(func() {
		cleanup, err := teststore.OpenPostgres(t, context.Background(), base)
		if err != nil {
			t.Errorf("open postgres to drop schema %s: %v", schema, err)
			return
		}
		if _, err := teststore.Exec(context.Background(), cleanup, `DROP SCHEMA IF EXISTS `+schema+` CASCADE`); err != nil {
			t.Errorf("drop schema %s: %v", schema, err)
		}
		_ = cleanup.Close()
	})
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	st, err := teststore.OpenPostgres(t, ctx, base+sep+"search_path="+schema, opts...)
	if err != nil {
		t.Fatalf("open postgres schema %s: %v", schema, err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}
