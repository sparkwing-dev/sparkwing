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

func TestPostgresBlobReadBatchKeepsCandidateSnapshot(t *testing.T) {
	target := storetest.NewPostgres(t)
	store.CheckPostgresBlobReadBatchKeepsCandidateSnapshotForTest(t, target.Open(t), func(hook func(string)) *store.Store {
		return store.OpenQueryHookPostgresForTest(t, target.DSN(), hook)
	})
}

func TestPostgresBlobReadBatchMatchesEachProducer(t *testing.T) {
	store.CheckPostgresBlobReadBatchMatchesEachProducerForTest(t, storetest.OpenPostgres(t))
}
