package wingd

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func drainingRunnerDaemon(t *testing.T, fixture *runnerHTTPFixture) *Daemon {
	t.Helper()
	d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
	d.cfg.Runs = fixture
	if _, err := d.beginDrain(); err != nil {
		t.Fatal(err)
	}
	return d
}

func probeDraining(t *testing.T, d *Daemon, query string) bool {
	t.Helper()
	w := httptest.NewRecorder()
	d.controllerHTTP(http.NotFoundHandler()).ServeHTTP(w, controllerHTTPRequest(t, http.MethodGet, "probe"+query, "", true))
	var ack wingwire.HelloAck
	if err := json.Unmarshal(w.Body.Bytes(), &ack); err != nil || w.Code != http.StatusOK {
		t.Fatalf("probe%s: %d %s", query, w.Code, w.Body)
	}
	return ack.Draining
}

// A v0.99.0 process refuses any other number, so an upgrade in place would fail halfway.
func TestProbeAnswersTheProtocolV099ClientsRequire(t *testing.T) {
	d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
	w := httptest.NewRecorder()
	d.controllerHTTP(http.NotFoundHandler()).ServeHTTP(w, controllerHTTPRequest(t, http.MethodGet, "probe", "", true))
	var ack struct {
		ProtocolMajor int    `json:"protocol_major"`
		BuildIdentity string `json:"build_identity"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &ack); err != nil {
		t.Fatal(err)
	}
	if ack.ProtocolMajor != 4 || ack.BuildIdentity != "wingwire-v4-durable-http-host-only" {
		t.Fatalf("probe = %+v; a v0.99.0 client refuses this controller", ack)
	}
}

func TestDrainingControllerRefusesNewRuns(t *testing.T) {
	d := drainingRunnerDaemon(t, &runnerHTTPFixture{})
	for _, run := range []string{"new", string(wingwire.NodeHostParticipant("new", "job")), string(wingwire.RemoteRunID("https://controller", "new"))} {
		if w := admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, run, 1)); w.Code != http.StatusServiceUnavailable {
			t.Errorf("admission of %q while draining = %d %s", run, w.Code, w.Body)
		}
		if !probeDraining(t, d, "?run="+url.QueryEscape(run)) {
			t.Errorf("probe for %q hid the drain", run)
		}
	}
	if !probeDraining(t, d, "") {
		t.Error("probe without a run hid the drain")
	}
}

func TestDrainingControllerAdmitsRunsItsRunnerHolds(t *testing.T) {
	d := drainingRunnerDaemon(t, &runnerHTTPFixture{retiring: "runner", holds: func(run string) (bool, error) { return run == "held", nil }})
	held := string(wingwire.NodeHostParticipant("held", "job"))
	if state := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, held, 1))); state.Grant == nil {
		t.Errorf("admission of a held run's job = %+v, want a grant", state)
	}
	if probeDraining(t, d, "?run=held") {
		t.Error("probe told a held run's job to wait for the drain")
	}
	if w := admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "new", 1)); w.Code != http.StatusServiceUnavailable {
		t.Errorf("admission of a new run beside a held one = %d %s", w.Code, w.Body)
	}
	if !probeDraining(t, d, "?run=new") || !probeDraining(t, d, "") {
		t.Error("probe hid the drain from work the runner does not hold")
	}
	d.shutdownWithReason("test")
	if w := admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "held", 1)); w.Code != http.StatusServiceUnavailable {
		t.Errorf("admission after shutdown began = %d %s", w.Code, w.Body)
	}
}

func TestDrainingControllerReportsAFailedHeldRunLookup(t *testing.T) {
	d := drainingRunnerDaemon(t, &runnerHTTPFixture{retiring: "runner", holds: func(string) (bool, error) { return false, errors.New("store unavailable") }})
	probe := httptest.NewRecorder()
	d.controllerHTTP(http.NotFoundHandler()).ServeHTTP(probe, controllerHTTPRequest(t, http.MethodGet, "probe?run=held", "", true))
	for name, w := range map[string]*httptest.ResponseRecorder{
		"admission": admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "held", 1)), "probe": probe,
	} {
		var body struct{ Error struct{ Message string } }
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != http.StatusServiceUnavailable || body.Error.Message != "store unavailable" {
			t.Errorf("%s with an unreadable store = %d %s", name, w.Code, w.Body)
		}
	}
}

func TestDrainingControllerRefusesRunsHeldByASelfDrainedRunner(t *testing.T) {
	fixture := &runnerHTTPFixture{instance: localhostwire.LocalRunnerInstance{ID: "runner", State: "active"}, holds: func(string) (bool, error) { return true, nil }}
	d := drainingRunnerDaemon(t, fixture)
	w := httptest.NewRecorder()
	d.localRunnerHTTP(http.NotFoundHandler()).ServeHTTP(w, runnerHTTPRequest(t, t.Context(), http.MethodPost, "/runner/drain", nil))
	if w.Code != http.StatusOK || fixture.instance.State != "draining" {
		t.Fatalf("runner drained itself: %d, state %s", w.Code, fixture.instance.State)
	}
	for _, drain := range []string{"restart", "stop"} {
		if drain == "stop" {
			if err := d.retireLocalRunner(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		if w := admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "held", 1)); w.Code != http.StatusServiceUnavailable {
			t.Errorf("%s: admission for a self-drained runner's run = %d %s", drain, w.Code, w.Body)
		}
		if !probeDraining(t, d, "?run=held") {
			t.Errorf("%s: probe hid the drain from a self-drained runner's run", drain)
		}
	}
}
