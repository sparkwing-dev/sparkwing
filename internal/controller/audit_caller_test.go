package controller

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
)

func TestRequestLogIdentifiesSocketCaller(t *testing.T) {
	for _, tc := range []struct {
		name         string
		local, empty bool
		method, line string
	}{
		{"read", true, false, "GET", "http"},
		{"write", true, false, "POST", "audit"},
		{"empty local poll", true, true, "POST", "http"},
		{"remote read", false, false, "GET", "http"},
		{"empty remote poll", false, true, "POST", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			ctx := t.Context()
			if tc.local {
				ctx = localhostwire.WithLocalSocketPeer(ctx, localhostwire.LocalPeerIdentity{PID: 731})
			}
			r := httptest.NewRequestWithContext(ctx, tc.method, "http://example.test/health", nil)
			r.Header.Set("User-Agent", "sparkwing-runner/v1.2.3 synthetic-secret")
			r.Header.Set("X-Client-Pid", "99999")
			logger := slog.New(slog.NewJSONHandler(&out, nil))
			logRequest(ctx, logger, r, &auditRecord{route: r.URL.Path, emptyPoll: tc.empty}, http.StatusOK, 0, "")
			if tc.line == "" {
				if out.Len() != 0 {
					t.Fatalf("empty remote poll emitted a record: %s", out.String())
				}
				return
			}
			records := auditLines(t, &out, tc.line)
			if len(records) != 1 || records[0]["client_class"] != "sparkwing-runner/v1.2.3" || strings.Contains(out.String(), "synthetic-secret") || strings.Contains(out.String(), "99999") {
				t.Fatalf("caller log %s", out.String())
			}
			pid, hasPID := records[0]["client_pid"]
			if hasPID != tc.local || hasPID && pid != float64(731) {
				t.Fatalf("caller PID %v, expected local=%t", pid, tc.local)
			}
		})
	}
}
