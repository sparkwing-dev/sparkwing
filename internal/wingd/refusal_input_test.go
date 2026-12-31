package wingd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/crontimer"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func TestRunnerRegistrationRefusalNamesTheCause(t *testing.T) {
	valid := localhostwire.LocalRunnerInstance{ID: "instance", PID: os.Getpid(), ProcessBirth: "reused"}
	with := func(edit func(*localhostwire.LocalRunnerInstance)) localhostwire.LocalRunnerInstance {
		changed := valid
		edit(&changed)
		return changed
	}
	for _, tc := range []struct {
		name  string
		input any
		want  string
	}{
		{"unknown field", map[string]string{"nickname": "x"}, `decode runner registration: json: unknown field "nickname"`},
		{"invalid id", with(func(i *localhostwire.LocalRunnerInstance) { i.ID = "a/b" }), `id "a/b"`},
		{"lifecycle state", with(func(i *localhostwire.LocalRunnerInstance) { i.State = "active" }), `state "active"`},
		{"reused pid", valid, fmt.Sprintf("PID %d was reused", os.Getpid())},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
			d.cfg.Runs = &runnerHTTPFixture{}
			response := httptest.NewRecorder()
			d.localRunnerHTTP(http.NotFoundHandler()).ServeHTTP(response, runnerHTTPRequest(t, t.Context(), http.MethodPost, "", tc.input))
			wantRefusalMessage(t, response, tc.want)
		})
	}
	t.Run("data after the object", func(t *testing.T) {
		request := httptest.NewRequest(http.MethodPost, localRunnerPath, strings.NewReader(`{"id":"instance"} {}`))
		request.Header.Set("Content-Type", "application/json")
		_, err := registerLocalRunnerHTTP(httptest.NewRecorder(), request, &runnerHTTPFixture{}, "local:1", localhostwire.LocalPeerIdentity{})
		if err == nil || !strings.Contains(err.Error(), "one JSON object") {
			t.Fatalf("refusal = %v, want it to ask for one JSON object", err)
		}
	})
}

func TestUnknownPriorityModeNamesTheAcceptedOnes(t *testing.T) {
	d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
	admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "run", 1)))
	response := admissionHTTPCall(t, d, http.MethodPost, "/priority", wingwire.SetPriority{RunID: "run", Mode: "middle"})
	wantRefusalMessage(t, response, `unknown priority mode "middle"; use front or back`)
}

func wantRefusalMessage(t *testing.T, response *httptest.ResponseRecorder, want string) {
	t.Helper()
	var body struct {
		Error apierr.Error `json:"error"`
	}
	err := json.Unmarshal(response.Body.Bytes(), &body)
	if err != nil || !strings.Contains(body.Error.Message, want) {
		t.Fatalf("HTTP %d %q (%v), want a message containing %q", response.Code, response.Body, err, want)
	}
}

func TestRuntimeRefusalsNameTheirInput(t *testing.T) {
	open := func(context.Context, string) (LocalController, error) { return nil, nil }
	for _, tc := range []struct {
		name string
		cfg  LocalRuntimeConfig
		want string
	}{
		{"no factory", LocalRuntimeConfig{}, "Open"},
		{"preset store", LocalRuntimeConfig{Open: open, Admission: Config{Runs: &runtimeControllerFixture{}}}, "Admission.Runs"},
		{"preset API", LocalRuntimeConfig{Open: open, Admission: Config{ServeAPI: func(context.Context, net.Listener) {}}}, "Admission.ServeAPI"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewLocalRuntime(tc.cfg); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("refusal = %v, want it to name %s", err, tc.want)
			}
		})
	}
	t.Run("another home", func(t *testing.T) {
		r, other := newRuntimeFixture(t, &runtimeControllerFixture{}), t.TempDir()
		err := r.Run(t.Context(), LocalStartOptions{Home: other, Version: "v1"})
		if err == nil || !strings.Contains(err.Error(), r.layout.home) || !strings.Contains(err.Error(), other) {
			t.Fatalf("refusal = %v, want it to name %s and %s", err, r.layout.home, other)
		}
	})
}

func TestLifecycleRefusesAnotherHomeByName(t *testing.T) {
	runtime := newLifecycleRuntime()
	runtime.failure = errors.New("store cannot open")
	lifecycle := NewLocalLifecycle(runtime, nil)
	home, other := t.TempDir(), t.TempDir()
	if _, err := lifecycle.EnsureStarted(t.Context(), LocalStartOptions{Home: home}); !errors.Is(err, runtime.failure) {
		t.Fatal(err)
	}
	_, err := lifecycle.EnsureStarted(t.Context(), LocalStartOptions{Home: other})
	if err == nil || !strings.Contains(err.Error(), home) || !strings.Contains(err.Error(), other) {
		t.Fatalf("refusal = %v, want it to name %s and %s", err, home, other)
	}
}

func TestRunnerStartRefusalsNameTheirInput(t *testing.T) {
	const secret = "captured-value"
	for _, tc := range []struct {
		name, id string
		edit     func(*crontimer.Host)
		want     string
	}{
		{"id with a newline", "a\nb", func(*crontimer.Host) {}, `instance "a\nb"`},
		{"relative home", "instance", func(h *crontimer.Host) { h.Home = "relative-home" }, `home "relative-home"`},
		{"relative Sparkwing home", "instance", func(h *crontimer.Host) { h.SparkwingHome = "relative-state" }, `Sparkwing home "relative-state"`},
		{"relative executable", "instance", func(h *crontimer.Host) { h.Binary = "relative-bin" }, `executable "relative-bin"`},
		{"malformed environment name", "instance", func(h *crontimer.Host) { h.Env = map[string]string{"BAD=NAME": secret} }, `"BAD=NAME"`},
		{"NUL in an environment value", "instance", func(h *crontimer.Host) { h.Env = map[string]string{"TOKEN": secret + "\x00"} }, `"TOKEN"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			host := crontimer.Host{GOOS: "unsupported", Home: root, SparkwingHome: root, Binary: filepath.Join(root, "sparkwing")}
			tc.edit(&host)
			err := StartLocalRunnerProcess(t.Context(), host, tc.id, RunnerLimits{}, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), secret) {
				t.Fatalf("refusal = %v, want it to name %s and no value", err, tc.want)
			}
		})
	}
}
