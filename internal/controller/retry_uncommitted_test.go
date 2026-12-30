package controller_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/controller"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

func TestRetryRouteRefusesARunStartedWithUncommittedChanges(t *testing.T) {
	f := newFloodServer(t, controller.FloodPolicy{})
	request := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+f.token)
		return f.serve(req)
	}
	for _, uncommitted := range []bool{true, false} {
		intake := computeIntake("build")
		body, err := json.Marshal(intake)
		if err != nil {
			t.Fatal(err)
		}
		submit := httptest.NewRequest(http.MethodPost, "/api/v1/runs", strings.NewReader(string(body)))
		submit.Header.Set("Content-Type", "application/json")
		submit.Header.Set("Authorization", "Bearer "+f.token)
		submit.Header.Set("Idempotency-Key", intake.IdempotencyKey)
		if uncommitted {
			submit.Header.Set(controllerwire.UncommittedChangesHeader, "true")
		}
		first := floodRun(t, f.serve(submit), http.StatusCreated)
		if err := teststore.SeedRunFinish(f.st, t.Context(), store.DefaultTeam, first.RunID, "failed", "boom"); err != nil {
			t.Fatal(err)
		}
		list := f.cookieRequest(http.MethodGet, "/api/v1/runs/"+first.RunID, "")
		list.Header.Set("Accept", "application/json")
		w := f.serve(list)
		var detail controllerwire.RunDetail
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &detail) != nil || detail.Inputs.UncommittedChanges != uncommitted {
			t.Fatalf("GET run = %d %s; want uncommitted_changes=%t", w.Code, w.Body, uncommitted)
		}
		for _, mode := range []string{"failed", "all"} {
			w := request(http.MethodPost, "/api/v1/runs/"+first.RunID+"/retry", `{"mode":"`+mode+`","idempotency_key":"`+first.RunID+mode+`"}`)
			if !uncommitted {
				floodRun(t, w, http.StatusOK)
				continue
			}
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "uncommitted changes") || !strings.Contains(w.Body.String(), "sparkwing run build") {
				t.Fatalf("retry %s = %d %s; want a 400 naming the changes and a new run", mode, w.Code, w.Body)
			}
		}
	}
}
