package store_test

import (
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
)

func TestPostgresOwnerPlacementByShape(t *testing.T) {
	store.OwnerPlacementByShape(t, func(t *testing.T) *store.Store { return storetest.OpenPostgres(t) })
}

func BenchmarkPostgresOwnerSnapshotPendingJobs(b *testing.B) {
	store.OwnerSnapshotPendingJobs(b, storetest.OpenPostgresFor)
}

func TestPostgresOwnerPlacementProbeTakesManyJobs(t *testing.T) {
	store.OwnerPlacementProbeManyJobs(t, func(t *testing.T) *store.Store { return storetest.OpenPostgres(t) })
}

func TestPostgresOwnerPlacementByShapeKeepsEveryPerJobInput(t *testing.T) {
	store.OwnerPlacementPerJobInputs(t, func(t *testing.T) *store.Store { return storetest.OpenPostgres(t) })
}

func TestPostgresOwnerPlacementShapeKeepsOnlyReadSettings(t *testing.T) {
	store.OwnerPlacementShapeKey(t, func(t *testing.T) *store.Store { return storetest.OpenPostgres(t) })
}

func TestPostgresOwnerWaitsForOccupiedConcurrencyGroup(t *testing.T) {
	store.OwnerGroupWait(t, func(t *testing.T) *store.Store { return storetest.OpenPostgres(t) })
}
