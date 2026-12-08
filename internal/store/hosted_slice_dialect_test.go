package store_test

import (
	"strconv"
	"testing"
	"time"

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

func TestPostgresHostedSlicePreparationAndRetry(t *testing.T) {
	t.Setenv("SPARKWING_HOSTED_SLICE_SECONDS", "180")
	t.Run("launcher preparation and unstarted cancel", func(t *testing.T) { store.CheckHostedSlicePreparation(t, hostedSlicePostgres(t)) })
	t.Run("retry", func(t *testing.T) { store.CheckHostedSliceRetry(t, hostedSlicePostgres(t)) })
	t.Run("memo", func(t *testing.T) { store.CloudMemoBilling(t, hostedSlicePostgres) })
}

func TestPostgresLateHoldRenewalKeepsTheStop(t *testing.T) {
	for _, value := range []string{"", "180"} {
		name := "default"
		if value != "" {
			name = value
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv("SPARKWING_HOSTED_SLICE_SECONDS", value)
			store.CheckLateHoldRenewal(t, hostedSlicePostgres(t))
		})
	}
}

func TestPostgresHostedSliceFallback(t *testing.T) {
	t.Setenv("SPARKWING_HOSTED_SLICE_SECONDS", "180")
	store.CheckHostedSliceFallback(t, hostedSlicePostgres(t))
}

func TestPostgresHostedSliceOverflowFixed(t *testing.T) {
	t.Setenv("SPARKWING_HOSTED_SLICE_SECONDS", "180")
	t.Run("saved", func(t *testing.T) { store.CheckHostedSliceOverflowFixed(t, hostedSlicePostgres(t), false) })
	t.Run("per run", func(t *testing.T) { store.CheckHostedSliceOverflowFixed(t, hostedSlicePostgres(t), true) })
}

func TestPostgresHostedSliceAboveLeaseCap(t *testing.T) {
	store.CheckHostedSliceAboveLeaseCap(t, hostedSlicePostgres(t))
}

func TestPostgresLateHoldOwnerAndEvaluationKeepTheStop(t *testing.T) {
	t.Run("owner", func(t *testing.T) { store.CheckLateHoldOwner(t, hostedSlicePostgres(t), true) })
	t.Run("unmetered owner", func(t *testing.T) { store.CheckLateHoldOwner(t, hostedSlicePostgres(t), false) })
	t.Run("eval", func(t *testing.T) { store.CheckLateHoldEval(t, hostedSlicePostgres(t)) })
}

func TestPostgresLateHoldReapsAtRefusal(t *testing.T) {
	t.Setenv("SPARKWING_HOSTED_SLICE_SECONDS", "180")
	store.CheckLateHoldReapsAtRefusal(t, hostedSlicePostgres(t))
}

func TestPostgresHostedSliceRequiresDirectProvenance(t *testing.T) {
	t.Setenv("SPARKWING_HOSTED_SLICE_SECONDS", "180")
	for _, mode := range []string{"tenant", "mismatch", "at award"} {
		t.Run(mode, func(t *testing.T) {
			store.CheckHostedSliceRequiresDirectProvenance(t, hostedSlicePostgres(t), mode, 130*time.Second, 1900)
		})
		t.Run(mode+" with prepaid time left", func(t *testing.T) {
			store.CheckHostedSliceRequiresDirectProvenance(t, hostedSlicePostgres(t), mode, 20*time.Second, 1800)
		})
	}
}

func TestPostgresLateHoldReapsAfterComputeTransition(t *testing.T) {
	t.Setenv("SPARKWING_HOSTED_SLICE_SECONDS", "180")
	for _, mode := range []string{"start", "retry", "clock behind"} {
		t.Run(mode, func(t *testing.T) { store.CheckLateHoldReapsAfterComputeTransition(t, hostedSlicePostgres(t), mode) })
	}
}
