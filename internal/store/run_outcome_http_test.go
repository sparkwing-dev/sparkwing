package store_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controller"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

func TestLocalRunOutcomePollStatementBudget(t *testing.T) {
	st := storetest.NewSQLite(t).Open(t)
	const runID = "run-local"
	var run store.Run
	run.ID, run.Pipeline, run.Status = runID, "test", "running"
	if err := teststore.SeedRun(st, t.Context(), store.DefaultTeam, run); err != nil {
		t.Fatal(err)
	}
	handler := controller.New(st, nil).WithPeerIdentity(func(*http.Request) capability.Subject {
		return capability.Subject{Kind: capability.SubjectLocal, ID: "local:fixture"}
	}).Handler()
	read := func(query, status string) controllerwire.RunDetail {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/runs/"+runID+query, nil)
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		var detail controllerwire.RunDetail
		if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &detail) != nil || detail.ID != runID || detail.Status != status {
			t.Fatalf("run outcome = %d %s, want %s", resp.Code, resp.Body, status)
		}
		return detail
	}
	if detail := read("", "running"); detail.Number == 0 {
		t.Fatal("the ordinary run read lost its detail")
	}

	counter := st.TestOnlyCountStatements(t)
	read("?projection=outcome", "running")
	count := counter.Take()
	t.Logf("idle run outcome used %d statements", count.Statements)
	if count.Statements > 23 {
		t.Fatalf("idle run outcome used %d statements, want at most 23", count.Statements)
	}
	if err := teststore.SeedRunFinish(st, t.Context(), store.DefaultTeam, runID, "cancelled", ""); err != nil {
		t.Fatal(err)
	}
	read("?projection=outcome", "cancelled")
}
