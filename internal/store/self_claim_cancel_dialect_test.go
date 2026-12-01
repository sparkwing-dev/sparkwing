package store_test

import (
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
)

func TestSelfClaimCancellationPostgres(t *testing.T) {
	store.SelfClaimCancellation(t, storetest.OpenPostgres)
}
