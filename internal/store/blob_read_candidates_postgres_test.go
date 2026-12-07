package store_test

import (
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
)

func TestPostgresBlobReadCandidatesMatchRepositoryScan(t *testing.T) {
	store.CheckPostgresBlobReadCandidatesForTest(t, storetest.OpenPostgres(t))
}
