package controller

import (
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

// OpenPostgresTestStore opens a store in a schema of its own on the Postgres server
// SPARKWING_TEST_PG_URL names, dropped when the test ends, and skips the test when none is
// named unless SPARKWING_REQUIRE_PG is set.
func OpenPostgresTestStore(t *testing.T, opts ...store.Option) *store.Store {
	t.Helper()
	return teststore.OpenPostgresSchema(t, opts...)
}
