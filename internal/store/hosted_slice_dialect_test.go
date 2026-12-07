package store_test

import (
	"strconv"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
)

func TestPostgresHostedSliceBilling(t *testing.T) {
	for _, seconds := range []int64{60, 120, 180} {
		value := strconv.FormatInt(seconds, 10)
		t.Run(value, func(t *testing.T) {
			t.Setenv("SPARKWING_HOSTED_SLICE_SECONDS", value)
			t.Run("settlement", func(t *testing.T) {
				store.CheckHostedSliceBilling(t, hostedSlicePostgres(t), seconds)
			})
			t.Run("reap", func(t *testing.T) {
				store.CheckHostedSliceReap(t, hostedSlicePostgres(t), seconds)
			})
		})
	}
}

func hostedSlicePostgres(t *testing.T) *store.Store {
	t.Helper()
	s := storetest.OpenPostgres(t)
	if _, err := s.DB().ExecContext(t.Context(), `INSERT INTO teams(name,created_at,updated_at) VALUES ('a',1,1),('b',1,1)`); err != nil {
		t.Fatal(err)
	}
	return s
}
