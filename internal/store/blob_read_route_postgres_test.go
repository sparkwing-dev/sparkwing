package store_test

import (
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
)

func TestPostgresBlobReadRoutesMatchLegacy(t *testing.T) {
	store.CheckPostgresBlobReadRoutesMatchLegacyForTest(t, storetest.OpenPostgres(t))
}
