package store_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

func TestRunListCountsTheJobsOfRunningRunsOnly(t *testing.T) {
	bothDialects(t, func(t *testing.T, target *storetest.Target) {
		st, ctx := target.Open(t), t.Context()
		for id, status := range map[string]string{"active": "running", "ended": "success"} {
			if err := teststore.SeedRun(st, ctx, store.DefaultTeam, store.Run{RunSummary: runstate.RunSummary{ID: id, Pipeline: "build", Status: status, StartedAt: time.Now()}}); err != nil {
				t.Fatal(err)
			}
			for _, job := range []string{"compile", "test", "deploy"} {
				if err := teststore.SeedNode(st, ctx, store.Node{RunID: id, NodeID: job, Status: "running"}); err != nil {
					t.Fatal(err)
				}
			}
			for job, outcome := range map[string]runstate.NodeState{"compile": runstate.NodeSuccess, "test": runstate.NodeFailed} {
				if err := teststore.SeedNodeFinish(st, ctx, store.DefaultTeam, runspec.NodeRef{RunID: runspec.RunID(id), NodeID: runspec.NodeID(job)}, runstate.NodeResult{Outcome: outcome}); err != nil {
					t.Fatal(err)
				}
			}
		}
		runs, err := teststore.ForTeam(t, st, store.DefaultTeam).ListRuns(ctx, store.RunFilter{})
		if err != nil || len(runs) != 2 {
			t.Fatalf("runs = %+v, %v", runs, err)
		}
		for _, run := range runs {
			done, total := 0, 0
			if run.ID == "active" {
				done, total = 2, 3
			}
			if raw, err := json.Marshal(run); err != nil || strings.Contains(string(raw), "JobsDone") {
				t.Errorf("run %s encodes as %s, %v; only the list route sends the counts", run.ID, raw, err)
			}
			if run.JobsDone != done || run.JobsTotal != total {
				t.Errorf("run %s counts %d of %d jobs done, want %d of %d", run.ID, run.JobsDone, run.JobsTotal, done, total)
			}
		}
	})
}
