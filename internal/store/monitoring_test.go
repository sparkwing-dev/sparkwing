package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

func TestRunTrendsUseTheStoreDialect(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	now := time.Now()
	for _, run := range []struct{ id, pipeline string }{{"first", "alpha"}, {"second", "alpha"}, {"other", "beta"}} {
		if err := teststore.ForTeam(t, st, store.DefaultTeam).TestOnlySeedRun(ctx, store.Run{RunSummary: runstate.RunSummary{ID: run.id, Pipeline: run.pipeline, Status: "success", StartedAt: now}}); err != nil {
			t.Fatal(err)
		}
	}
	tenant, err := st.ForTeam(ctx, store.DefaultTeam)
	if err != nil {
		t.Fatal(err)
	}
	trends, err := tenant.ListRunTrends(ctx, now.Add(-time.Hour), "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if len(trends) != 2 {
		t.Fatalf("trends = %+v, want the two alpha runs", trends)
	}
}
