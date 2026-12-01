package controller_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/controller"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
)

func TestControllerHandlersServeNoDaemonProfile(t *testing.T) {
	uid := uint32(os.Getuid())
	peer := localhostwire.LocalPeerIdentity{GOOS: runtime.GOOS, UID: &uid}
	server := controller.New(nil, nil).WithDashboard(controller.Dashboard{})
	local := server.HTTP()
	for name, handler := range map[string]http.Handler{"hosted": server.Handler(), "shared API": local.API, "shared dashboard": local.Dashboard} {
		for _, path := range []string{"/api/v1/local/controller/profile?type=heap", "/debug/pprof/heap", "/debug/pprof/profile?seconds=1"} {
			request := httptest.NewRequestWithContext(localhostwire.WithLocalSocketPeer(t.Context(), peer), http.MethodGet, path, nil)
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			if recorder.Code == http.StatusOK || bytes.HasPrefix(recorder.Body.Bytes(), []byte{0x1f, 0x8b}) {
				t.Fatalf("%s handler served %s: HTTP %d", name, path, recorder.Code)
			}
		}
	}
}
