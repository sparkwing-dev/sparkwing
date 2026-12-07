package store_test

import (
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
)

func TestPostgresBlobReadSetStatementCountDoesNotGrowWithUnselectedHistory(t *testing.T) {
	store.CheckPostgresBlobReadSetStatementCountForTest(t, storetest.OpenPostgres(t))
}

func TestPostgresBlobReadSetDecisionsMatchLegacy(t *testing.T) {
	store.CheckPostgresBlobReadSetDecisionsForTest(t, storetest.OpenPostgres(t))
}
