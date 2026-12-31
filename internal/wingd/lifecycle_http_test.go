package wingd

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
)

func controllerHTTPRequest(t *testing.T, method, path, body string, socket bool) *http.Request {
	t.Helper()
	peer, err := controllerPeerIdentity()
	if err != nil {
		t.Fatal(err)
	}
	ctx := localhostwire.WithLocalPeer(t.Context(), peer)
	if socket {
		ctx = context.WithValue(ctx, socketPeerContextKey{}, true)
	}
	return httptest.NewRequestWithContext(ctx, method, controllerHTTPPath+path, strings.NewReader(body))
}

func TestControllerHTTPRefusesBrowserIdentityAndCookies(t *testing.T) {
	d, err := New(Config{Home: t.TempDir(), Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	called := false
	d.localControl = func() LocalStatus { called = true; return LocalStatus{} }
	request := controllerHTTPRequest(t, http.MethodGet, "status", "", false)
	request.Header.Set("Cookie", "sw_session=browser-cookie")
	recorder := httptest.NewRecorder()
	d.controllerHTTP(http.NotFoundHandler()).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusUnauthorized || called {
		t.Fatalf("browser authority: status=%d mutation=%t", recorder.Code, called)
	}
	var envelope struct{ Error struct{ Message string } }
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil || envelope.Error.Message != "controller lifecycle requires a verified local socket peer" {
		t.Fatalf("local socket refusal lost its repair context: %s (%v)", recorder.Body, err)
	}
}

func TestLocalRoutesForbidAnotherAccount(t *testing.T) {
	d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
	for path, route := range map[string]func(http.Handler) http.Handler{
		admissionHTTPPath + "/queue": d.admissionHTTP,
		localRunnerPath:              d.localRunnerHTTP,
		controllerHTTPPath + "probe": d.controllerHTTP,
	} {
		t.Run(path, func(t *testing.T) {
			ctx := context.WithValue(localhostwire.WithLocalPeer(t.Context(), localhostwire.LocalPeerIdentity{GOOS: "plan9"}), socketPeerContextKey{}, true)
			recorder := httptest.NewRecorder()
			route(http.NotFoundHandler()).ServeHTTP(recorder, httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil))
			if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), "peer platform does not match") {
				t.Fatalf("another account: HTTP %d %s, want 403 naming the mismatch", recorder.Code, recorder.Body)
			}
		})
	}
}

func TestUnreadableControllerAccountIsAnInternalFailure(t *testing.T) {
	ctx := context.WithValue(localhostwire.WithLocalPeer(t.Context(), localhostwire.LocalPeerIdentity{GOOS: "linux"}), socketPeerContextKey{}, true)
	_, subject, refusal := socketPeerSubject(ctx, "machine admission", func() (localhostwire.LocalPeerIdentity, error) {
		return localhostwire.LocalPeerIdentity{}, errors.New("token lookup failed")
	})
	if subject != "" || refusal == nil || refusal.Code != hosterr.Internal || refusal.Message != "read the controller's own account: token lookup failed" {
		t.Fatalf("subject=%q refusal=%+v, want an internal failure naming the cause", subject, refusal)
	}
}

func TestControllerHTTPReportsOwnerState(t *testing.T) {
	d, err := New(Config{Home: t.TempDir(), Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	d.localControl = func() LocalStatus {
		return LocalStatus{Running: true, PID: 123, Version: "test", Activity: LocalActivity{Runs: 2, Unknown: true}}
	}
	recorder := httptest.NewRecorder()
	d.controllerHTTP(http.NotFoundHandler()).ServeHTTP(recorder, controllerHTTPRequest(t, http.MethodGet, "status", "", true))
	var status LocalStatus
	if err := json.Unmarshal(recorder.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if recorder.Code != http.StatusOK || !status.Running || status.Activity.Runs != 2 || !status.Activity.Unknown {
		t.Fatalf("owner state: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestControllerHTTPDrainPersistenceFailureStopsDaemon(t *testing.T) {
	persistence := &admissionMemoryStore{}
	d := newHTTPAdmissionTest(t, persistence)
	persistence.fail = true
	recorder := httptest.NewRecorder()
	d.controllerHTTP(http.NotFoundHandler()).ServeHTTP(recorder, controllerHTTPRequest(t, http.MethodPost, "drain", "", true))
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("drain persistence failure: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	select {
	case <-d.quit:
	default:
		t.Fatal("failed drain retained the elected daemon")
	}
}

func TestControllerHTTPNamesTheRemovedDashboardRoute(t *testing.T) {
	d, err := New(Config{Home: t.TempDir(), Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	d.controllerHTTP(http.NotFoundHandler()).ServeHTTP(recorder, controllerHTTPRequest(t, http.MethodPost, "dashboard", `{"address":"127.0.0.1:4343"}`, true))
	var envelope struct {
		Error struct{ Code, Message, Hint string } `json:"error"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil || recorder.Code != http.StatusNotFound || envelope.Error.Code != "unsupported_route" ||
		!strings.Contains(envelope.Error.Message, "removed") || !strings.Contains(envelope.Error.Hint, "sparkwing dashboard open") {
		t.Fatalf("removed route: %d %s %v", recorder.Code, recorder.Body.String(), err)
	}
}
