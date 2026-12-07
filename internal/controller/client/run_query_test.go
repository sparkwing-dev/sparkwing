package client

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
)

func TestRunQueryFiltersReachController(t *testing.T) {
	now := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	c := testEngine(t, func(req *http.Request) (*http.Response, error) {
		q := req.URL.Query()
		for key, want := range map[string]string{"pipeline": "build", "status": "!success", "sha": "abc123", "error": "permission denied", "search": "deploy -test", "view": "summary", "root_only": "true", "after_number": "42", "started_after": now.Format(time.RFC3339Nano), "started_before": now.Format(time.RFC3339Nano), "finished_after": now.Format(time.RFC3339Nano), "finished_before": now.Format(time.RFC3339Nano)} {
			if got := q.Get(key); got != want {
				t.Errorf("%s = %q, want %q", key, got, want)
			}
		}
		if !reflect.DeepEqual(q["branch"], []string{"main", "!release"}) || !reflect.DeepEqual(q["repo"], []string{"acme/api", "acme/web"}) {
			t.Errorf("lost repeated filters: %v", q)
		}
		return engineResponse(200, `{"runs":[],"next_cursor":"","truncated":false}`), nil
	})
	_, err := c.ListRuns(t.Context(), controllerwire.RunQuery{Limit: 20, Pipeline: "build", Status: "!success", SHA: "abc123", Error: "permission denied", Search: "deploy -test", View: controllerwire.RunViewSummary, RootOnly: true, AfterNumber: 42, Branches: []string{"main", "!release"}, Repos: []string{"acme/api", "acme/web"}, StartedAfter: now, StartedBefore: now, FinishedAfter: now, FinishedBefore: now})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRunPageValidatesTheReturnedView(t *testing.T) {
	for _, tc := range []struct {
		name, fields string
		valid        bool
	}{
		{"previous controller", "", true},
		{"summary", `,"view":"summary"`, true},
		{"unknown", `,"view":"other"`, false},
		{"duplicate", `,"view":"summary","view":"summary"`, false},
		{"noncanonical", `,"View":"summary"`, false},
		{"null", `,"view":null`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testEngine(t, func(*http.Request) (*http.Response, error) {
				return engineResponse(200, `{"runs":[],"next_cursor":"","truncated":false`+tc.fields+`}`), nil
			})
			_, err := c.ListRuns(t.Context(), controllerwire.RunQuery{Limit: 1, View: controllerwire.RunViewSummary})
			if (err == nil) != tc.valid {
				t.Fatalf("valid %v, error %v", tc.valid, err)
			}
		})
	}
}

func TestSummaryIgnoresFieldsOutsideItsWireType(t *testing.T) {
	p := controllerwire.RunSummaryPage{View: controllerwire.RunViewSummary, Runs: []controllerwire.RunSummary{{ID: "build"}}}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var page struct {
		Runs []map[string]any `json:"runs"`
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatal(err)
	}
	page.Runs[0]["jobs"] = []any{map[string]any{"id": "unselected"}}
	page.Runs[0]["inputs"].(map[string]any)["proof_eligible"] = true
	raw, err = json.Marshal(map[string]any{"view": p.View, "runs": page.Runs, "truncated": false, "next_cursor": ""})
	if err != nil {
		t.Fatal(err)
	}
	c := testEngine(t, func(*http.Request) (*http.Response, error) { return engineResponse(200, string(raw)), nil })
	result, err := c.ListRuns(t.Context(), controllerwire.RunQuery{Limit: 1, View: p.View})
	if err != nil || len(result.Runs) != 1 || result.Runs[0].ID != "build" || result.Runs[0].Jobs != nil || result.Runs[0].Inputs.ProofEligible {
		t.Fatalf("summary returned detail-only fields: %+v, %v", result, err)
	}
}
