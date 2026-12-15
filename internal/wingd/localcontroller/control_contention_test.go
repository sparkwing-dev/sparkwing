package localcontroller

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/controller"
	controllerclient "github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	wingclient "github.com/sparkwing-dev/sparkwing/internal/wingd/client"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

type pausedAdmissionStore struct {
	inner   atomic.Pointer[store.Store]
	armed   atomic.Bool
	entered chan struct{}
	proceed chan struct{}
}

func (s *pausedAdmissionStore) LoadMachineAdmission(ctx context.Context) ([]byte, error) {
	return s.inner.Load().LoadMachineAdmission(ctx)
}

func (s *pausedAdmissionStore) MachineRunArrival(ctx context.Context, run string) (uint64, error) {
	return s.inner.Load().MachineRunArrival(ctx, run)
}

func (s *pausedAdmissionStore) SaveMachineAdmissionWithArrivals(ctx context.Context, data []byte, arrivals map[string]uint64) error {
	if s.armed.CompareAndSwap(true, false) {
		s.entered <- struct{}{}
		<-s.proceed
	}
	return s.inner.Load().SaveMachineAdmissionWithArrivals(ctx, data, arrivals)
}

type contendedController struct {
	home        string
	binding     Binding
	admission   *pausedAdmissionStore
	api         controllerclient.EngineOptions
	requested   chan error
	releaseOnce sync.Once
}

const (
	contendedRun = "live-run"
	admittedRun  = "contention-holder"
)

func seedLiveRun(t *testing.T, ctx context.Context, b Binding, run string) error {
	seedOwnerContext(t, ctx, b, run, true)
	started := time.Unix(0, 1)
	if err := teststore.SeedTriggerClaim(b.Store, ctx, b.Tenant.Team(), run, runstate.Actor{CapabilityPrefix: "owner-cap", NodeFence: runspec.NodeFence{RunID: runspec.RunID(run), Holder: "owner", Generation: 7}}, time.Now().Add(limits.DefaultLease), &started); err != nil {
		return err
	}
	var sealed runspec.SealedRequest
	if err := stateSQL(t, b).QueryRowContext(ctx, `SELECT request_json FROM runs WHERE id=?`, run).Scan(jsonColumn{&sealed}); err != nil {
		return err
	}
	sealed.RunID, sealed.Request.Version, sealed.Request.Team, sealed.Request.Pipeline = run, 1, string(b.Tenant.Team()), "pipeline"
	raw, err := json.Marshal(sealed)
	if err != nil {
		return err
	}
	_, err = stateSQL(t, b).ExecContext(ctx, `UPDATE runs SET request_json=? WHERE id=?`, raw, run)
	return err
}

func startContendedController(t *testing.T) *contendedController {
	t.Helper()
	c := &contendedController{home: t.TempDir(), admission: &pausedAdmissionStore{entered: make(chan struct{}, 1), proceed: make(chan struct{})}, requested: make(chan error, 1)}
	bound := make(chan Binding, 1)
	factory := Config{Bind: func(ctx context.Context, b Binding) (Services, error) {
		c.admission.inner.Store(b.Store)
		for _, run := range []string{contendedRun, admittedRun} {
			if err := seedLiveRun(t, ctx, b, run); err != nil {
				return Services{}, err
			}
		}
		services := serviceFixture(b)
		services.HTTP = controller.New(b.Store, nil).WithEngineController(b.Controller).HTTP()
		bound <- b
		return services, nil
	}}
	runtime, err := wingd.NewLocalRuntime(wingd.LocalRuntimeConfig{Admission: wingd.Config{Home: c.home, AdmissionStore: c.admission}, Dashboard: wingd.DashboardSettings{Address: "127.0.0.1:0"}, Open: factory.Open})
	if err != nil {
		t.Fatal(err)
	}
	lifecycle := wingd.NewLocalLifecycle(runtime, nil)
	const version = "v0.71.0"
	if _, err := lifecycle.EnsureStarted(t.Context(), wingd.LocalStartOptions{Home: c.home, Version: version}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := lifecycle.Stop(context.Background()); err != nil {
			t.Error(err)
		}
	})
	c.binding = <-bound
	sock, err := wingd.SocketPath(c.home)
	if err != nil {
		t.Fatal(err)
	}
	c.api = controllerclient.EngineOptions{URL: wingclient.APIBaseURL, HTTP: wingclient.NewAPIClient(wingd.APISocketBeside(sock))}

	c.admission.armed.Store(true)
	go func() {
		client, err := wingclient.EnsureDaemon(context.Background(), wingclient.Options{Home: c.home, Version: version, NoTakeover: true, Spawn: func(string, string) error { return wingclient.ErrNoDaemon }})
		if err != nil {
			c.requested <- err
			return
		}
		defer client.Close()
		held, err := client.Acquire(context.Background(), wingwire.AdmissionRequest{RunID: wingwire.HolderRef(admittedRun), Resources: wingwire.HostResources{Cores: 1}, CostSource: wingwire.CostSourcePin}, nil)
		if held != nil {
			err = held.Release()
		}
		c.requested <- err
	}()
	select {
	case <-c.admission.entered:
	case err := <-c.requested:
		t.Fatalf("admission request ended before its save: %v", err)
	}
	// safety: registered after the lifecycle's Stop so it runs first; a failed test must not leave admission paused.
	t.Cleanup(c.release)
	return c
}

func (c *contendedController) release() { c.releaseOnce.Do(func() { close(c.admission.proceed) }) }

type jsonColumn struct{ into any }

func (j jsonColumn) Scan(value any) error {
	raw, ok := value.([]byte)
	if !ok {
		return fmt.Errorf("request_json is %T, want bytes", value)
	}
	return json.Unmarshal(raw, j.into)
}

func (c *contendedController) queryAsSecondRun(t *testing.T) {
	t.Helper()
	status, err := wingclient.QueryLocalController(t.Context(), c.home)
	if err != nil {
		t.Fatalf("status probe failed while admission waited on the store: %v", err)
	}
	if !status.Running {
		t.Fatalf("status = %+v, want a running controller", status)
	}
	sock, err := wingd.SocketPath(c.home)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := wingclient.Probe(t.Context(), sock); err != nil || info.Draining {
		t.Fatalf("daemon probe = %+v, %v; want a live daemon", info, err)
	}
}

func TestSecondRunReachesTheControllerWhileAdmissionWaitsBehindAStoreTransaction(t *testing.T) {
	c := startContendedController(t)
	// safety: this transaction holds the database's write lock, as a large plan acceptance does, so the admission
	// save waits on it with the daemon lock held and the store's only connection busy.
	plan, err := stateSQL(t, c.binding).BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = plan.Rollback() })
	if _, err := plan.ExecContext(t.Context(), `UPDATE teams SET updated_at=updated_at`); err != nil {
		t.Fatal(err)
	}
	c.release()

	c.queryAsSecondRun(t)

	reader, err := controllerclient.NewRunReader(c.api)
	if err != nil {
		t.Fatal(err)
	}
	engine, err := controllerclient.NewEngineClient(c.api)
	if err != nil {
		t.Fatal(err)
	}
	read := make(chan error, 1)
	go func() {
		_, err := reader.ReadRun(context.Background(), contendedRun)
		read <- err
	}()
	cancelled := make(chan error, 1)
	go func() {
		_, err := engine.Cancel(context.Background(), contendedRun, controllerwire.CancelRequest{})
		cancelled <- err
	}()
	if err := plan.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := <-read; err != nil {
		t.Fatalf("runs status after the transaction: %v", err)
	}
	if err := <-cancelled; err != nil {
		t.Fatalf("runs cancel after the transaction: %v", err)
	}
	if err := <-c.requested; err != nil {
		t.Fatalf("admission request: %v", err)
	}
	row, err := c.binding.Tenant.ReadRun(t.Context(), contendedRun)
	if err != nil || row.CancelRequestedAt == nil {
		t.Fatalf("run cancellation not recorded: cancel requested=%v: %v", row.CancelRequestedAt, err)
	}
}

func TestRunStatusAndCancelDoNotWaitForTheDaemonLock(t *testing.T) {
	c := startContendedController(t)

	c.queryAsSecondRun(t)
	reader, err := controllerclient.NewRunReader(c.api)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := reader.ReadRun(ctx, contendedRun); err != nil {
		t.Fatalf("runs status while admission holds the daemon lock: %v", err)
	}
	engine, err := controllerclient.NewEngineClient(c.api)
	if err != nil {
		t.Fatal(err)
	}
	cancelled := make(chan error, 1)
	go func() {
		_, err := engine.Cancel(context.Background(), contendedRun, controllerwire.CancelRequest{})
		cancelled <- err
	}()
	// safety: the cancellation commits at once, but its reply waits for machine admission to record it.
	for {
		committed := c.binding.Store.NextCommit()
		row, err := c.binding.Tenant.ReadRun(ctx, contendedRun)
		if err != nil {
			t.Fatalf("run cancellation not committed while admission holds the daemon lock: %v", err)
		}
		if row.CancelRequestedAt != nil {
			break
		}
		select {
		case err := <-cancelled:
			t.Fatalf("runs cancel replied before its cancellation committed: %v", err)
		case <-ctx.Done():
			t.Fatal("run cancellation not committed while admission holds the daemon lock")
		case <-committed:
		}
	}
	c.release()
	if err := <-cancelled; err != nil {
		t.Fatalf("runs cancel: %v", err)
	}
	if err := <-c.requested; err != nil {
		t.Fatalf("admission request: %v", err)
	}
}
