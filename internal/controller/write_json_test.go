package controller

import (
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUnencodableAnswerIsALoggedServerError(t *testing.T) {
	handler, logs := auditHarness(t, "/api/v1/trends", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"utilization": math.NaN()})
	})
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/api/v1/trends", nil))
	const want = `{"error":{"code":"internal","message":"internal server error"}}`
	if got := strings.TrimSpace(answer.Body.String()); answer.Code != http.StatusInternalServerError || got != want {
		t.Errorf("answer = %d %q, want 500 %s", answer.Code, got, want)
	}
	failures := auditLines(t, logs, "http request failed")
	if len(failures) != 1 || failures[0]["err"] != "encode response: json: unsupported value: NaN" {
		t.Errorf("logged failures = %v, want the encoding failure once", failures)
	}
}
