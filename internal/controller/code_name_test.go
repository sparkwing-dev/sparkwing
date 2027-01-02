package controller

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestEveryRunRouteShowsTheStoredCodeAnswer(t *testing.T) {
	for _, tt := range []struct{ field, value, absent string }{
		{"code_name", "stored-name", "code_name_unknown"},
		{"code_name_unknown", "stored reason", "code_name"},
	} {
		t.Run(tt.field, func(t *testing.T) {
			server, _ := engineRuntimeStore(t)
			engineSQL(t, server.Store, `UPDATE runs SET status='success',finished_at=1,`+tt.field+`=? WHERE team='a' AND id='run'`, tt.value)
			options, _, api := memberObservationOptions(t, server.Store, nil)
			token, err := options.Bearer(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			body := func(path string) map[string]any {
				t.Helper()
				r := httptest.NewRequest(http.MethodGet, path, nil)
				r.Header.Set("Authorization", "Bearer "+token)
				r.Header.Set("Accept", "application/json")
				w := httptest.NewRecorder()
				api.Handler().ServeHTTP(w, r)
				var out map[string]any
				if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != http.StatusOK {
					t.Fatalf("%s: HTTP %d %s", path, w.Code, w.Body)
				}
				return out
			}
			listed := func(path string) map[string]any {
				t.Helper()
				runs, ok := body(path)["runs"].([]any)
				if !ok || len(runs) != 1 {
					t.Fatalf("%s lists %v", path, runs)
				}
				return runs[0].(map[string]any)
			}
			for view, run := range map[string]map[string]any{
				"status": body("/api/v1/runs/run"), "receipt": body("/api/v1/runs/run/receipt"),
				"latest": body("/api/v1/pipelines/ci/latest?from_any_run=true"),
				"list":   listed("/api/v1/runs?limit=1"), "summary": listed("/api/v1/runs?limit=1&view=summary"),
			} {
				if _, present := run[tt.absent]; present || run[tt.field] != tt.value {
					t.Errorf("%s: %s=%v %s=%v", view, tt.field, run[tt.field], tt.absent, run[tt.absent])
				}
			}
		})
	}
}
