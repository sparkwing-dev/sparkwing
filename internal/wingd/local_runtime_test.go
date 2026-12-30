package wingd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
)

type runtimeControllerFixture struct {
	FuncRunStore
	home       string
	reconcile  func(context.Context) (LocalActivity, error)
	background func(context.Context, LocalReports) error
	http       func() localhostwire.LocalHTTP
	closed     atomic.Bool
	closeErr   error
}

func (f *runtimeControllerFixture) Reconcile(ctx context.Context) (LocalActivity, error) {
	if f.reconcile != nil {
		return f.reconcile(ctx)
	}
	return LocalActivity{}, nil
}

func (f *runtimeControllerFixture) Run(ctx context.Context, report LocalReports) error {
	if f.background != nil {
		return f.background(ctx, report)
	}
	<-ctx.Done()
	return nil
}

func (f *runtimeControllerFixture) HTTP() localhostwire.LocalHTTP {
	if f.http != nil {
		return f.http()
	}
	return localhostwire.LocalHTTP{API: http.NotFoundHandler(), Dashboard: http.NotFoundHandler()}
}

func (f *runtimeControllerFixture) Close() error {
	held, err := LockHeld(f.home)
	if err != nil {
		return err
	}
	if !held {
		return errors.New("store closed after ownership was released")
	}
	f.closed.Store(true)
	return f.closeErr
}

type runtimeListener struct {
	closed chan struct{}
	once   sync.Once
}

type failedRuntimeListener struct {
	net.Listener
	failure error
}

func (l *failedRuntimeListener) Accept() (net.Conn, error) { return nil, l.failure }

type drainingRuntimeListener struct {
	net.Listener
	once              sync.Once
	closes            atomic.Int32
	stopping, release chan struct{}
	failure           error
}

func (l *drainingRuntimeListener) Close() error {
	l.closes.Add(1)
	l.once.Do(func() { close(l.stopping) })
	<-l.release
	return errors.Join(l.Listener.Close(), l.failure)
}

func (l *runtimeListener) Accept() (net.Conn, error) { <-l.closed; return nil, net.ErrClosed }
func (l *runtimeListener) Close() error              { l.once.Do(func() { close(l.closed) }); return nil }

func (l *runtimeListener) Addr() net.Addr { return &net.UnixAddr{Name: "runtime-fixture", Net: "unix"} }

func newRuntimeFixture(t *testing.T, controller *runtimeControllerFixture) *localRuntime {
	t.Helper()
	if controller.home == "" {
		controller.home = t.TempDir()
	}
	runtime, err := NewLocalRuntime(LocalRuntimeConfig{Admission: Config{Home: controller.home, Sampler: runtimeSampler{}}, Dashboard: DashboardSettings{Address: "127.0.0.1:0"}, Open: func(_ context.Context, home string) (LocalController, error) {
		held, err := LockHeld(home)
		if err != nil || !held {
			return nil, errors.New("store opened before ownership")
		}
		return controller, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	r := runtime.(*localRuntime)
	r.listen = func(string, string) (net.Listener, error) { return &runtimeListener{closed: make(chan struct{})}, nil }
	t.Cleanup(func() {
		r.mu.Lock()
		session := r.run
		r.mu.Unlock()
		if session == nil {
			return
		}
		select {
		case <-session.done:
			return
		default:
		}
		if err := r.Drain(context.Background()); err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	})
	return r
}

type runtimeSampler struct{}

func (runtimeSampler) Sample() (HostStat, error) {
	return HostStat{TotalCores: 4, TotalMemoryBytes: 8 << 30, FreeMemoryBytes: 8 << 30}, nil
}

func TestLocalRuntimeOwnsStoreUntilAllServicesJoin(t *testing.T) {
	f := &runtimeControllerFixture{}
	joined := make(chan struct{})
	f.background = func(ctx context.Context, _ LocalReports) error {
		<-ctx.Done()
		if f.closed.Load() {
			return errors.New("store closed before consumer joined")
		}
		close(joined)
		return nil
	}
	r := newRuntimeFixture(t, f)
	lifecycle := NewLocalLifecycle(r, nil)
	status, err := lifecycle.EnsureStarted(t.Context(), LocalStartOptions{Home: f.home, Version: "v1"})
	if err != nil || !status.Running || status.PID == 0 {
		t.Fatalf("start: %+v, %v", status, err)
	}
	if err := lifecycle.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	<-joined
	if !f.closed.Load() {
		t.Fatal("store not closed")
	}
	if held, err := LockHeld(f.home); err != nil || held {
		t.Fatalf("ownership after shutdown: %v, %v", held, err)
	}
}

func TestLocalRuntimeFixtureCleanupJoinsConsumers(t *testing.T) {
	f := &runtimeControllerFixture{}
	joined := make(chan struct{})
	f.background = func(ctx context.Context, _ LocalReports) error {
		<-ctx.Done()
		close(joined)
		return nil
	}
	t.Run("controller", func(t *testing.T) {
		r := newRuntimeFixture(t, f)
		if _, err := NewLocalLifecycle(r, nil).EnsureStarted(t.Context(), LocalStartOptions{Home: f.home, Version: "v1"}); err != nil {
			t.Fatal(err)
		}
	})
	select {
	case <-joined:
	default:
		t.Error("fixture cleanup left its consumer running")
	}
	if !f.closed.Load() {
		t.Error("fixture cleanup left its store open")
	}
}

func TestLocalRuntimeRefusesConcurrentOwnerBeforeOpeningStore(t *testing.T) {
	f := &runtimeControllerFixture{}
	r := newRuntimeFixture(t, f)
	d, err := New(Config{Home: f.home})
	if err != nil {
		t.Fatal(err)
	}
	won, err := d.elect()
	if err != nil || !won {
		t.Fatalf("election: %v %v", won, err)
	}
	defer d.releaseLock()
	if err := r.Run(t.Context(), LocalStartOptions{Home: f.home, Version: "v1", Standalone: true}); !errors.Is(err, ErrNotElected) {
		t.Fatalf("second owner: %v", err)
	}
	if f.closed.Load() {
		t.Fatal("losing election opened services")
	}
	lifecycle := NewLocalLifecycle(r, nil)
	if _, err := lifecycle.EnsureStarted(t.Context(), LocalStartOptions{Home: f.home, Version: "v1"}); !errors.Is(err, ErrNotElected) {
		t.Fatalf("lost on-demand election: %v", err)
	}
}

func TestLocalRuntimeReadinessWaitsForReconciliation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entered, release := make(chan struct{}), make(chan struct{})
		f := &runtimeControllerFixture{reconcile: func(ctx context.Context) (LocalActivity, error) {
			close(entered)
			select {
			case <-release:
				return LocalActivity{Runs: 1}, nil
			case <-ctx.Done():
				return LocalActivity{}, ctx.Err()
			}
		}}
		r := newRuntimeFixture(t, f)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- r.Run(ctx, LocalStartOptions{Home: f.home, Version: "v1"}) }()
		<-entered
		ready := make(chan error, 1)
		go func() { _, err := r.AwaitReady(ctx); ready <- err }()
		synctest.Wait()
		select {
		case err := <-ready:
			t.Fatalf("ready before reconciliation: %v", err)
		default:
		}
		close(release)
		if err := <-ready; err != nil {
			t.Fatal(err)
		}
		status, err := r.Status(ctx)
		if err != nil || status.Activity.Runs != 1 {
			t.Fatalf("status: %+v %v", status, err)
		}
		if err := r.Drain(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestLocalRuntimeStartupFailuresReleaseOwnership(t *testing.T) {
	for _, stage := range []string{"reconcile", "api_bind", "api_serve", "admission_accept", "consumer"} {
		t.Run(stage, func(t *testing.T) {
			failure := errors.New(stage + " failed")
			f := &runtimeControllerFixture{}
			r := newRuntimeFixture(t, f)
			switch stage {
			case "reconcile":
				f.reconcile = func(context.Context) (LocalActivity, error) { return LocalActivity{}, failure }
			case "api_bind":
				r.listen = func(network, address string) (net.Listener, error) {
					if network == "unix" && address == r.layout.apiSock {
						return nil, failure
					}
					return &runtimeListener{closed: make(chan struct{})}, nil
				}
			case "api_serve":
				r.listen = func(network, address string) (net.Listener, error) {
					listener := &runtimeListener{closed: make(chan struct{})}
					if network == "unix" && address == r.layout.apiSock {
						return &failedRuntimeListener{Listener: listener, failure: failure}, nil
					}
					return listener, nil
				}
			case "admission_accept":
				r.listen = func(network, address string) (net.Listener, error) {
					listener := &runtimeListener{closed: make(chan struct{})}
					if network == "unix" && address == r.layout.sock {
						return &failedRuntimeListener{Listener: listener, failure: failure}, nil
					}
					return listener, nil
				}
			case "consumer":
				f.background = func(context.Context, LocalReports) error { return failure }
			}
			err := r.Run(t.Context(), LocalStartOptions{Home: f.home, Version: "v1"})
			if !errors.Is(err, failure) {
				t.Fatalf("failure: %v", err)
			}
			if !f.closed.Load() {
				t.Fatal("store leaked")
			}
			if held, err := LockHeld(f.home); err != nil || held {
				t.Fatalf("ownership: %v %v", held, err)
			}
		})
	}
}

func TestLocalRuntimeWrongHomeNeverOpensIt(t *testing.T) {
	f := &runtimeControllerFixture{}
	r := newRuntimeFixture(t, f)
	if err := r.Run(t.Context(), LocalStartOptions{Home: t.TempDir(), Version: "v1"}); err == nil {
		t.Fatal("accepted another home")
	}
	if f.closed.Load() {
		t.Fatal("opened wrong home")
	}
}

func TestInstalledLocalRuntimeRemainsIdleUntilStopped(t *testing.T) {
	// safety: Go's process-wide signal goroutine must start outside a synctest bubble.
	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, os.Interrupt)
	signal.Stop(interrupt)
	synctest.Test(t, func(t *testing.T) {
		f := &runtimeControllerFixture{}
		r := newRuntimeFixture(t, f)
		r.cfg.Installed = func(context.Context) (bool, error) { return true, nil }
		lifecycle := NewLocalLifecycle(r, nil)
		if _, err := lifecycle.EnsureStarted(t.Context(), LocalStartOptions{Home: f.home, Version: "v1"}); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := lifecycle.Stop(context.Background()); err != nil {
				t.Error(err)
			}
		}()
		// bug: an idle controller must remain available when the next client arrives.
		time.Sleep(time.Hour)
		synctest.Wait()
		status, err := lifecycle.Status(t.Context())
		if err != nil || !status.Running || status.Activity != (LocalActivity{}) || f.closed.Load() {
			t.Fatalf("idle controller stopped: %+v, %v, closed=%t", status, err, f.closed.Load())
		}
		again, err := lifecycle.EnsureStarted(t.Context(), LocalStartOptions{Home: f.home, Version: "v1"})
		if err != nil || !again.Running || again.PID != status.PID {
			t.Fatalf("next client: %+v, %v", again, err)
		}
		if err := lifecycle.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
		status, err = lifecycle.Status(t.Context())
		if err != nil || status.Running || !f.closed.Load() {
			t.Fatalf("explicit stop: %+v, %v, closed=%t", status, err, f.closed.Load())
		}
	})
}

func TestLocalRuntimeJoinsAPIAndPreservesShutdownFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		apiStopping, release := make(chan struct{}), make(chan struct{})
		failure := errors.New("final API flush failed")
		closeFailure := errors.New("store close failed")
		f := &runtimeControllerFixture{closeErr: closeFailure}
		r := newRuntimeFixture(t, f)
		var apiListener *drainingRuntimeListener
		r.listen = func(network, address string) (net.Listener, error) {
			listener := &runtimeListener{closed: make(chan struct{})}
			if network == "unix" && address == r.layout.apiSock {
				apiListener = &drainingRuntimeListener{Listener: listener, stopping: apiStopping, release: release, failure: failure}
				return apiListener, nil
			}
			return listener, nil
		}
		lifecycle := NewLocalLifecycle(r, nil)
		if _, err := lifecycle.EnsureStarted(t.Context(), LocalStartOptions{Home: f.home, Version: "v1"}); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- lifecycle.Stop(t.Context()) }()
		<-apiStopping
		synctest.Wait()
		if f.closed.Load() {
			t.Fatal("store closed while API drains")
		}
		close(release)
		if err := <-done; !errors.Is(err, failure) || !errors.Is(err, closeFailure) {
			t.Fatalf("shutdown failures: %v", err)
		}
		if got := apiListener.closes.Load(); got != 1 {
			t.Fatalf("API listener closed %d times, want one owner", got)
		}
	})
}

func TestLocalRuntimeFailedStartupCanRetry(t *testing.T) {
	f := &runtimeControllerFixture{}
	r := newRuntimeFixture(t, f)
	failed := true
	f.reconcile = func(context.Context) (LocalActivity, error) {
		if failed {
			failed = false
			return LocalActivity{}, errors.New("store temporarily unavailable")
		}
		return LocalActivity{}, nil
	}
	lifecycle := NewLocalLifecycle(r, nil)
	opts := LocalStartOptions{Home: f.home, Version: "v1"}
	if _, err := lifecycle.EnsureStarted(t.Context(), opts); err == nil {
		t.Fatal("startup failure hidden")
	}
	if _, err := lifecycle.EnsureStarted(t.Context(), opts); err != nil {
		t.Fatal(err)
	}
	if err := lifecycle.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestLocalRuntimeCancellationJoinsReconciliation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entered, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
		f := &runtimeControllerFixture{reconcile: func(ctx context.Context) (LocalActivity, error) {
			close(entered)
			<-ctx.Done()
			close(cancelled)
			<-release
			return LocalActivity{}, ctx.Err()
		}}
		r := newRuntimeFixture(t, f)
		lifecycle := NewLocalLifecycle(r, nil)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := lifecycle.EnsureStarted(ctx, LocalStartOptions{Home: f.home, Version: "v1"})
			done <- err
		}()
		<-entered
		cancel()
		<-cancelled
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("returned while reconciliation still uses store: %v", err)
		default:
		}
		if f.closed.Load() {
			t.Fatal("closed store before reconciliation joined")
		}
		if held, err := LockHeld(f.home); err != nil || !held {
			t.Fatalf("lost ownership during cleanup: %v %v", held, err)
		}
		close(release)
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("startup cancellation: %v", err)
		}
		if !f.closed.Load() {
			t.Fatal("store not closed after cancellation")
		}
	})
}

func TestLocalRuntimeReadinessDoesNotWaitForConsumerPreparation(t *testing.T) {
	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, os.Interrupt)
	signal.Stop(interrupt)
	synctest.Test(t, func(t *testing.T) {
		preparing := make(chan struct{})
		f := &runtimeControllerFixture{background: func(ctx context.Context, _ LocalReports) error {
			close(preparing)
			<-ctx.Done()
			return nil
		}}
		r := newRuntimeFixture(t, f)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- r.Run(ctx, LocalStartOptions{Home: f.home, Version: "v1"}) }()
		t.Cleanup(func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
		<-preparing
		ready := make(chan LocalStatus, 1)
		go func() {
			status, err := r.AwaitReady(ctx)
			if err != nil {
				t.Error(err)
			}
			ready <- status
		}()
		synctest.Wait()
		select {
		case status := <-ready:
			if !status.Running {
				t.Fatal("controller is not ready during consumer preparation")
			}
		default:
			t.Fatal("controller readiness waits on consumer preparation")
		}
	})
}

func TestLocalRuntimeDefersConsumersUntilPrivateAPIReady(t *testing.T) {
	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, os.Interrupt)
	signal.Stop(interrupt)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		entered, release, consumed := make(chan struct{}), make(chan struct{}), make(chan struct{})
		f := &runtimeControllerFixture{
			http: func() localhostwire.LocalHTTP {
				close(entered)
				select {
				case <-release:
				case <-ctx.Done():
				}
				return localhostwire.LocalHTTP{API: http.NotFoundHandler()}
			},
			background: func(ctx context.Context, _ LocalReports) error {
				close(consumed)
				<-ctx.Done()
				return nil
			},
		}
		r := newRuntimeFixture(t, f)
		done := make(chan error, 1)
		// safety: standalone binds no dashboard, so the API is the only HTTP() caller this hook gates.
		go func() { done <- r.Run(ctx, LocalStartOptions{Home: f.home, Version: "v1", Standalone: true}) }()
		t.Cleanup(func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
		<-entered
		synctest.Wait()
		select {
		case <-consumed:
			t.Fatal("consumer started before the private API was serving")
		default:
		}
		close(release)
		if status, err := r.AwaitReady(ctx); err != nil || !status.Running {
			t.Fatalf("readiness after API startup: %+v %v", status, err)
		}
		<-consumed
	})
}

func TestLocalRuntimeKeepsAPIUntilWorkersJoin(t *testing.T) {
	result := make(chan error, 1)
	entered := make(chan struct{})
	f := &runtimeControllerFixture{}
	r := newRuntimeFixture(t, f)
	r.listen = nil
	f.http = func() localhostwire.LocalHTTP {
		return localhostwire.LocalHTTP{API: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })}
	}
	f.background = func(ctx context.Context, _ LocalReports) error {
		close(entered)
		<-ctx.Done()
		held, err := LockHeld(f.home)
		if err != nil {
			result <- err
			return nil
		}
		if !held || f.closed.Load() {
			result <- fmt.Errorf("cleanup lost controller ownership: held=%t closed=%t", held, f.closed.Load())
			return nil
		}
		transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", r.layout.apiSock)
		}}
		defer transport.CloseIdleConnections()
		client := &http.Client{Transport: transport, Timeout: time.Second}
		response, err := client.Get("http://localhost/cleanup")
		if err == nil {
			response.Body.Close()
			if response.StatusCode != http.StatusNoContent {
				err = fmt.Errorf("cleanup status %d", response.StatusCode)
			}
		}
		result <- err
		return nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- r.Run(ctx, LocalStartOptions{Home: f.home, Version: "test", Standalone: true})
	}()
	if _, err := r.AwaitReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	<-entered
	cancel()
	if err := <-result; err != nil {
		t.Errorf("worker cleanup API: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if held, err := LockHeld(f.home); err != nil || held {
		t.Errorf("shutdown retained election ownership: held=%t err=%v", held, err)
	}
	if _, err := os.Stat(r.layout.apiSock); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("API socket remains: %v", err)
	}
}

func TestLocalRuntimeTellsItsControllerWhichRunsHoldTheMachine(t *testing.T) {
	f := &runtimeControllerFixture{}
	reported := make(chan LocalReports, 1)
	f.background = func(ctx context.Context, reports LocalReports) error {
		reported <- reports
		<-ctx.Done()
		return nil
	}
	r := newRuntimeFixture(t, f)
	lifecycle := NewLocalLifecycle(r, nil)
	if _, err := lifecycle.EnsureStarted(t.Context(), LocalStartOptions{Home: f.home, Version: "v1"}); err != nil {
		t.Fatal(err)
	}
	reports := <-reported
	if reports.HoldsRun == nil {
		t.Fatal("the controller cannot see admission tickets, so it never removes checkouts")
	}
	r.mu.Lock()
	d := r.run.daemon
	r.mu.Unlock()
	held := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "run-with-a-ticket", 1)))
	if !reports.HoldsRun("run-with-a-ticket") {
		t.Error("a run with a ticket does not hold the machine, so its checkout can be deleted")
	}
	if reports.HoldsRun("run-without-a-ticket") {
		t.Error("a run without a ticket holds the machine")
	}
	admissionResponse(t, admissionHTTPCall(t, d, http.MethodDelete, "/requests/"+held.ID, nil))
	if err := lifecycle.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestLocalRuntimeStatusReportsLocalRunner(t *testing.T) {
	f := &runtimeControllerFixture{}
	reported := make(chan LocalReports, 1)
	f.background = func(ctx context.Context, reports LocalReports) error {
		reported <- reports
		<-ctx.Done()
		return nil
	}
	r := newRuntimeFixture(t, f)
	lifecycle := NewLocalLifecycle(r, nil)
	status, err := lifecycle.EnsureStarted(t.Context(), LocalStartOptions{Home: f.home, Version: "v1"})
	if err != nil || status.Runner != LocalRunnerStarting || status.RunnerError != nil || status.Stopping {
		t.Fatalf("start: %+v, %v", status, err)
	}
	reports := <-reported
	check := func(want, message, hint string) {
		t.Helper()
		status, err := r.Status(t.Context())
		if err != nil || status.Runner != want {
			t.Fatalf("runner state %+v, %v; want %s", status, err, want)
		}
		if message == "" {
			if status.RunnerError != nil {
				t.Fatalf("running runner kept failure %+v", status.RunnerError)
			}
			return
		}
		if status.RunnerError == nil || status.RunnerError.Message != message || !strings.Contains(status.RunnerError.Hint, hint) {
			t.Fatalf("runner failure %+v; want %q with hint %q", status.RunnerError, message, hint)
		}
	}
	reports.Runner(UserManagerUnreachable("the local runner cannot start", "Failed to connect to bus: No such file or directory\n"))
	check(LocalRunnerUnavailable, "the local runner cannot start: the systemd user manager is unreachable (Failed to connect to bus: No such file or directory)", "loginctl enable-linger")
	reports.Runner(nil)
	check(LocalRunnerRunning, "", "")
	reports.Runner(errors.New("unit start timed out"))
	check(LocalRunnerUnavailable, "the local runner cannot start: unit start timed out", "d.log")
	if err := lifecycle.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
}
