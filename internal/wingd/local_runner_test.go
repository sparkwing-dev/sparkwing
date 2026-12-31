package wingd

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/sparkwing-dev/sparkwing/internal/crontimer"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/paths"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/pkg/testsupport/testenv"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

type runnerHTTPFixture struct {
	FuncRunStore
	mu       sync.Mutex
	instance localhostwire.LocalRunnerInstance
	holds    func(run string) (bool, error)
	retiring string
	// safety: naming must precede the drain, or an owner claiming between them is refused with no successor.
	namedAtDrain string
}

func (f *runnerHTTPFixture) SetRetiringLocalRunner(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.retiring = id
}

func (f *runnerHTTPFixture) named() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.retiring
}

func (f *runnerHTTPFixture) RetiringLocalRunnerHoldsRun(_ context.Context, run string) (bool, error) {
	if f.holds == nil || f.named() == "" {
		return false, nil
	}
	return f.holds(run)
}

func (f *runnerHTTPFixture) RegisterLocalRunner(_ context.Context, _ string, instance localhostwire.LocalRunnerInstance) (localhostwire.LocalRunnerInstance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	instance.State, instance.Machine = "registered", "machine"
	f.instance = instance
	return instance, nil
}

func (f *runnerHTTPFixture) ReadLocalRunner(context.Context, string, string) (localhostwire.LocalRunnerInstance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.instance, nil
}

func (f *runnerHTTPFixture) ActivateLocalRunner(context.Context, string, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.instance.State = "active"
	return nil
}

func (f *runnerHTTPFixture) DrainLocalRunner(context.Context, string, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.namedAtDrain = f.retiring
	f.instance.State = "draining"
	return nil
}

func (f *runnerHTTPFixture) StopLocalRunner(context.Context, string, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.instance.State = "stopped"
	return nil
}

func (f *runnerHTTPFixture) SettleJoinedLocalRunner(ctx context.Context, subject, id string) error {
	return f.StopLocalRunner(ctx, subject, id)
}

func runnerHTTPRequest(t *testing.T, ctx context.Context, method, path string, input any) *http.Request {
	t.Helper()
	r := admissionHTTPRequest(t, ctx, method, "", input)
	parsed := httptest.NewRequestWithContext(ctx, method, localRunnerPath+path, nil)
	r.URL = parsed.URL
	return r
}

func TestLocalRunnerHTTPRequiresSocketAndLiveProcess(t *testing.T) {
	d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
	fixture := &runnerHTTPFixture{}
	d.cfg.Runs = fixture
	handler := d.localRunnerHTTP(http.NotFoundHandler())
	birth, err := admissionProcessBirth(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	instance := localhostwire.LocalRunnerInstance{ID: "instance", CapabilityPrefix: "claimant", PID: os.Getpid(), ProcessBirth: birth, Version: "v1", BuildIdentity: "build"}
	peer, err := controllerPeerIdentity()
	if err != nil {
		t.Fatal(err)
	}
	browser := runnerHTTPRequest(t, t.Context(), http.MethodPost, "", instance)
	browser = browser.WithContext(localhostwire.WithLocalPeer(t.Context(), peer))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, browser)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("browser registered a runner: %d %s", w.Code, w.Body.String())
	}
	instance.ProcessBirth = "reused"
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, runnerHTTPRequest(t, t.Context(), http.MethodPost, "", instance))
	if w.Code != http.StatusForbidden || fixture.instance.ID != "" {
		t.Fatalf("unverified process persisted: %d %+v", w.Code, fixture.instance)
	}
	instance.ProcessBirth = birth
	instance.State = "active"
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, runnerHTTPRequest(t, t.Context(), http.MethodPost, "", instance))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("caller activated during registration: %d", w.Code)
	}
	instance.State = ""
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, runnerHTTPRequest(t, t.Context(), http.MethodPost, "", instance))
	if w.Code != http.StatusOK || fixture.instance.State != "registered" {
		t.Fatalf("verified registration: %d %s", w.Code, w.Body.String())
	}
}

func TestLocalRunnerHTTPDrainWakesIndependentWatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
		fixture := &runnerHTTPFixture{instance: localhostwire.LocalRunnerInstance{ID: "instance", State: "active"}}
		d.cfg.Runs = fixture
		handler := d.localRunnerHTTP(http.NotFoundHandler())
		watched := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, runnerHTTPRequest(t, t.Context(), http.MethodGet, "/instance?wait_state=active", nil))
			watched <- w
		}()
		synctest.Wait()
		select {
		case w := <-watched:
			t.Fatalf("watch returned without a lifecycle change: %d", w.Code)
		default:
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, runnerHTTPRequest(t, t.Context(), http.MethodPost, "/instance/drain", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("drain: %d %s", w.Code, w.Body.String())
		}
		w = <-watched
		var instance localhostwire.LocalRunnerInstance
		if err := json.Unmarshal(w.Body.Bytes(), &instance); err != nil || instance.State != "draining" {
			t.Fatalf("watch missed committed drain: %+v %v", instance, err)
		}
	})
}

func (f *runnerHTTPFixture) ActiveLocalRunner(context.Context, string) (localhostwire.LocalRunnerInstance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.instance.State == "draining" {
		return localhostwire.LocalRunnerInstance{}, &apierr.Error{Code: apierr.NotFound, Message: "no active runner"}
	}
	return f.instance, nil
}

func TestLocalRunnerActiveDiscoveryRequiresVerifiedSocket(t *testing.T) {
	d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
	fixture := &runnerHTTPFixture{instance: localhostwire.LocalRunnerInstance{ID: "successor", State: "active"}}
	d.cfg.Runs = fixture
	handler := d.localRunnerHTTP(http.NotFoundHandler())
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, localRunnerPath+"?state=active", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unverified discovery: %d", w.Code)
	}
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, runnerHTTPRequest(t, t.Context(), http.MethodGet, "?state=active", nil))
	var instance localhostwire.LocalRunnerInstance
	if err := json.Unmarshal(w.Body.Bytes(), &instance); err != nil || w.Code != http.StatusOK || instance != fixture.instance {
		t.Fatalf("active discovery: %d %+v %v", w.Code, instance, err)
	}
}

func TestControllerDrainRetiresTheRunnerOnlyForStop(t *testing.T) {
	exited := exec.Command("true")
	if err := exited.Run(); err != nil {
		testenv.Unavailable(t, "no exited process to stand in for a runner: ", err)
	}
	birth := "exited"
	for _, retire := range []bool{false, true} {
		t.Run(fmt.Sprint(retire), func(t *testing.T) {
			d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
			fixture := &runnerHTTPFixture{instance: localhostwire.LocalRunnerInstance{ID: "runner", PID: exited.Process.Pid, ProcessBirth: birth, State: "active"}}
			d.cfg.Runs = fixture
			woken := d.runnerWake.subscribe()
			path := "drain"
			if retire {
				path += "?runner=retire"
			}
			w := httptest.NewRecorder()
			d.controllerHTTP(http.NotFoundHandler()).ServeHTTP(w, controllerHTTPRequest(t, http.MethodPost, path, "", true))
			if w.Code != http.StatusOK {
				t.Fatalf("drain: %d %s", w.Code, w.Body.String())
			}
			fixture.mu.Lock()
			state, named := fixture.instance.State, fixture.namedAtDrain
			fixture.mu.Unlock()
			select {
			case <-woken:
				if !retire {
					t.Fatal("a restart drain woke runner watches")
				}
			default:
				if retire {
					t.Fatal("a stop drained the runner without waking its watch")
				}
			}
			if want := map[bool]runstate.LocalRunnerState{false: "active", true: "draining"}[retire]; state != want {
				t.Fatalf("runner state=%s, want %s", state, want)
			}
			if want := map[bool]string{false: "", true: "runner"}[retire]; named != want {
				t.Fatalf("controller named %q as the runner it retires before the drain, want %q", named, want)
			}
			// safety: once draining, the supervisor must not find a reason to start a replacement.
			w = httptest.NewRecorder()
			d.localRunnerHTTP(http.NotFoundHandler()).ServeHTTP(w, runnerHTTPRequest(t, t.Context(), http.MethodGet, "?state=active", nil))
			if w.Code != http.StatusServiceUnavailable {
				t.Fatalf("active discovery while stopping: %d", w.Code)
			}
		})
	}
}

func TestControllerStopRefusesAnUnretiredRunner(t *testing.T) {
	birth, err := admissionProcessBirth(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
		d.cfg.Runs = &runnerHTTPFixture{instance: localhostwire.LocalRunnerInstance{
			ID: "held-runner", PID: os.Getpid(), ProcessBirth: birth, State: "active",
		}}
		w := httptest.NewRecorder()
		d.controllerHTTP(http.NotFoundHandler()).ServeHTTP(w, controllerHTTPRequest(t, http.MethodPost, "drain?runner=retire", "", true))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("stop response while its runner was still alive: %d %s", w.Code, w.Body.String())
		}
		for _, text := range []string{"held-runner", "still finishing held work", "stops on its own", "sparkwing daemon status", "`sparkwing runs cancel` included", "the local controller is still stopping", "sparkwing daemon stop --force"} {
			if !strings.Contains(w.Body.String(), text) {
				t.Fatalf("incomplete shutdown lost %q: %s", text, w.Body.String())
			}
		}
		select {
		case <-d.quit:
			t.Fatal("stop closed the controller while its runner still held work")
		default:
		}
		// safety: the runner here is this test process, so only shutdown releases the controller's wait for it.
		d.shutdownWithReason("test")
	})
}

type runnerSetFixture struct {
	FuncRunStore
	mu        sync.Mutex
	instances map[string]localhostwire.LocalRunnerInstance
	activate  func()
	actives   int
}

func (f *runnerSetFixture) RegisterLocalRunner(_ context.Context, _ string, instance localhostwire.LocalRunnerInstance) (localhostwire.LocalRunnerInstance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	instance.State = "registered"
	f.instances[instance.ID] = instance
	return instance, nil
}

func (f *runnerSetFixture) ReadLocalRunner(_ context.Context, _, id string) (localhostwire.LocalRunnerInstance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.instances[id], nil
}

func (f *runnerSetFixture) ActiveLocalRunner(context.Context, string) (localhostwire.LocalRunnerInstance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.actives++
	for _, instance := range f.instances {
		if instance.State == "active" {
			return instance, nil
		}
	}
	return localhostwire.LocalRunnerInstance{}, &apierr.Error{Code: apierr.NotFound, Message: "no active runner"}
}

func (f *runnerSetFixture) ActivateLocalRunner(_ context.Context, _, id string) error {
	if f.activate != nil {
		f.activate()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for key, instance := range f.instances {
		if instance.State == "active" {
			instance.State = "draining"
			f.instances[key] = instance
		}
	}
	instance := f.instances[id]
	instance.State = "active"
	f.instances[id] = instance
	return nil
}

func (f *runnerSetFixture) DrainLocalRunner(_ context.Context, _, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	instance := f.instances[id]
	instance.State = "draining"
	f.instances[id] = instance
	return nil
}

func (*runnerSetFixture) SetRetiringLocalRunner(string) {}

func (*runnerSetFixture) RetiringLocalRunnerHoldsRun(context.Context, string) (bool, error) {
	return false, nil
}

func (f *runnerSetFixture) StopLocalRunner(context.Context, string, string) error { return nil }

func (f *runnerSetFixture) state(id string) runstate.LocalRunnerState {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.instances[id].State
}

func TestControllerStopRetiresAnActivatingSuccessorAndRefusesLaterOnes(t *testing.T) {
	exited := exec.Command("true")
	if err := exited.Run(); err != nil {
		testenv.Unavailable(t, "no exited process to stand in for a runner: ", err)
	}
	instance := func(id string, state runstate.LocalRunnerState) localhostwire.LocalRunnerInstance {
		return localhostwire.LocalRunnerInstance{ID: id, PID: exited.Process.Pid, ProcessBirth: "exited", State: state}
	}
	synctest.Test(t, func(t *testing.T) {
		d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
		entered, release := make(chan struct{}), make(chan struct{})
		fixture := &runnerSetFixture{instances: map[string]localhostwire.LocalRunnerInstance{
			"old": instance("old", "active"), "successor": instance("successor", "registered"), "late": instance("late", "registered"),
		}}
		fixture.activate = func() {
			close(entered)
			<-release
		}
		d.cfg.Runs = fixture
		runners := d.localRunnerHTTP(http.NotFoundHandler())
		activated := make(chan int, 1)
		go func() {
			w := httptest.NewRecorder()
			runners.ServeHTTP(w, runnerHTTPRequest(t, t.Context(), http.MethodPost, "/successor/activate", nil))
			activated <- w.Code
		}()
		<-entered
		stopped := make(chan int, 1)
		go func() {
			w := httptest.NewRecorder()
			d.controllerHTTP(http.NotFoundHandler()).ServeHTTP(w, controllerHTTPRequest(t, http.MethodPost, "drain?runner=retire", "", true))
			stopped <- w.Code
		}()
		// safety: once both goroutines are durably blocked, retirement is waiting on the activation that passed first.
		synctest.Wait()
		fixture.mu.Lock()
		early := fixture.actives
		fixture.mu.Unlock()
		if early != 0 {
			t.Fatal("retirement read the active runner while an activation was persisting")
		}
		fixture.activate = nil
		close(release)
		if code := <-activated; code != http.StatusOK {
			t.Fatalf("in-flight activation: %d", code)
		}
		if code := <-stopped; code != http.StatusOK {
			t.Fatalf("stop: %d", code)
		}
		if fixture.state("old") != "draining" || fixture.state("successor") != "draining" {
			t.Fatalf("stop missed a runner: old=%s successor=%s", fixture.state("old"), fixture.state("successor"))
		}
		for _, path := range []string{"/late/activate", ""} {
			w := httptest.NewRecorder()
			var body any
			if path == "" {
				body = instance("later", "")
			}
			runners.ServeHTTP(w, runnerHTTPRequest(t, t.Context(), http.MethodPost, path, body))
			if w.Code != http.StatusServiceUnavailable {
				t.Fatalf("%q while stopping: %d", path, w.Code)
			}
		}
		if fixture.state("late") != "registered" {
			t.Fatalf("a successor activated after stop: %s", fixture.state("late"))
		}
	})
}

func TestControllerStopRetryWaitsForPersistedDrainingRunner(t *testing.T) {
	birth, err := admissionProcessBirth(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
		fixture := &runnerSetFixture{instances: map[string]localhostwire.LocalRunnerInstance{
			"held": {ID: "held", PID: os.Getpid(), ProcessBirth: birth, State: "active"},
		}}
		d.cfg.Runs = fixture
		for attempt := 1; attempt <= 2; attempt++ {
			response := httptest.NewRecorder()
			d.controllerHTTP(http.NotFoundHandler()).ServeHTTP(response, controllerHTTPRequest(t, http.MethodPost, "drain?runner=retire", "", true))
			if fixture.state("held") != "draining" {
				t.Fatal("drain did not persist before timeout")
			}
			if response.Code != http.StatusServiceUnavailable {
				t.Fatalf("stop attempt %d closed controller with live draining runner: %d %s", attempt, response.Code, response.Body.String())
			}
			if !strings.Contains(response.Body.String(), "held") {
				t.Fatalf("stop attempt %d lost runner identity: %s", attempt, response.Body.String())
			}
			select {
			case <-d.quit:
				t.Fatalf("stop attempt %d closed controller before runner exit", attempt)
			default:
			}
		}
		// safety: the runner here is this test process, so only shutdown releases the controller's wait for it.
		d.shutdownWithReason("test")
	})
}

func (f *runnerHTTPFixture) LocalRunnerProcesses(context.Context, string) ([]localhostwire.LocalRunnerInstance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.instance.ID == "" {
		return nil, nil
	}
	return []localhostwire.LocalRunnerInstance{f.instance}, nil
}

func TestForcedStopKeepsTheRunnersWorkWhileASessionRecordCannotBeRead(t *testing.T) {
	d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
	t.Cleanup(func() { d.shutdownWithReason("fixture cleanup") })
	d.runnerHost = crontimer.Host{GOOS: "darwin", SparkwingHome: d.layout.home}
	runner := &runnerHTTPFixture{instance: localhostwire.LocalRunnerInstance{ID: "runner", State: "active"}}
	d.cfg.Runs = runner
	damaged := filepath.Join(paths.PathsAt(d.layout.home).SessionLedgerDir(), "run", "job", "4242-4343.json")
	if err := os.MkdirAll(filepath.Dir(damaged), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(damaged, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	stop := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		d.controllerHTTP(http.NotFoundHandler()).ServeHTTP(w, controllerHTTPRequest(t, http.MethodPost, "drain-force", "", true))
		return w
	}

	if w := stop(); w.Code == http.StatusOK || !strings.Contains(w.Body.String(), damaged) {
		t.Errorf("forced stop = %d %s, want a failure that names %s", w.Code, w.Body, damaged)
	} else {
		for _, want := range []string{"the runners are ended but their work is still held", "repair that path, or clean up what it tracks and delete it; to finish, retry sparkwing daemon stop --force"} {
			if !strings.Contains(w.Body.String(), want) {
				t.Errorf("forced stop said %s, want %q", w.Body, want)
			}
		}
	}
	if runner.instance.State != "active" {
		t.Errorf("runner = %s, want its work kept while its session may still run", runner.instance.State)
	}

	if err := os.Remove(damaged); err != nil {
		t.Fatal(err)
	}
	if w := stop(); w.Code != http.StatusOK || runner.instance.State != "stopped" {
		t.Errorf("forced stop after the repair = %d %s, runner %s", w.Code, w.Body, runner.instance.State)
	}
}
