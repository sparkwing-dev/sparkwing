package wingd

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func TestDashboardRefusalsAnswerTheStructuredError(t *testing.T) {
	const origin = "http://127.0.0.1:4343"
	for _, tc := range []struct {
		name, path, origin, body string
		status                   int
		want                     apierr.Error
	}{
		{"write without the dashboard's origin", "/api/v1/runs", "", "", http.StatusForbidden, apierr.Error{Code: hosterr.Forbidden, Message: "a dashboard write must come from the dashboard's own origin"}},
		{"sign-in without the dashboard's origin", "/login", "", "", http.StatusForbidden, apierr.Error{Code: hosterr.Forbidden, Message: "exchange a sign-in code from the dashboard's own origin"}},
		{"sign-out without the dashboard's origin", "/logout", "", "", http.StatusForbidden, apierr.Error{Code: hosterr.Forbidden, Message: "sign out from the dashboard's own origin"}},
		{"oversized sign-out", "/logout", origin, strings.Repeat(" ", 4097), http.StatusBadRequest, apierr.Error{Code: apierr.BadRequest, Message: "the sign-out body exceeds 4096 bytes; sign out with an empty body"}},
		{"write to a read-only dashboard", "/api/v1/runs", origin, "", http.StatusForbidden, apierr.Error{Code: hosterr.Forbidden, Message: "the dashboard is read-only"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logins := servingLogins(nil, origin)
			handler := guardDashboard(localhostwire.LocalHTTP{Dashboard: http.NotFoundHandler()}, "127.0.0.1:4343", logins, true)
			request := httptest.NewRequest(http.MethodPost, origin+tc.path, strings.NewReader(tc.body))
			request.Header.Set("Content-Type", "application/json")
			withSession(signInThrough(t, logins))(request)
			if tc.origin != "" {
				request.Header.Set("Origin", tc.origin)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			var want bytes.Buffer
			if err := hosterr.WriteJSON(&want, &tc.want); err != nil {
				t.Fatal(err)
			}
			if response.Code != tc.status || response.Header().Get("Content-Type") != "application/json" || response.Body.String() != want.String() {
				t.Fatalf("HTTP %d %s %q, want %d application/json %q", response.Code, response.Header().Get("Content-Type"), response.Body, tc.status, want.String())
			}
		})
	}
}
