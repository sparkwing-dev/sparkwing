package controller_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/controller"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

func TestRunListReportsTheProgressOfARunningRun(t *testing.T) {
	f := newFloodServer(t, controller.FloodPolicy{})
	run := store.Run{RunSummary: runstate.RunSummary{ID: "active", Pipeline: "build", Status: "running", StartedAt: time.Now()}}
	if err := teststore.SeedRun(f.st, t.Context(), store.DefaultTeam, run); err != nil {
		t.Fatal(err)
	}
	for _, job := range []string{"compile", "deploy"} {
		if err := teststore.SeedNode(f.st, t.Context(), store.Node{RunID: "active", NodeID: job, Status: "running"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := teststore.SeedNodeFinish(f.st, t.Context(), store.DefaultTeam, runspec.NodeRef{RunID: "active", NodeID: "compile"}, runstate.NodeResult{Outcome: runstate.NodeSuccess}); err != nil {
		t.Fatal(err)
	}
	w := f.serve(f.cookieRequest(http.MethodGet, "/api/v1/runs", ""))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"jobs_done":1,"jobs_total":2`) {
		t.Fatalf("GET runs = %d %s; want one of two jobs done", w.Code, w.Body)
	}
}
