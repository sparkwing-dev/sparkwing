package localcontroller

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/controller"
	"github.com/sparkwing-dev/sparkwing/internal/credentials"
	"github.com/sparkwing-dev/sparkwing/internal/fssecure"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/paths"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
)

// State supplies the local recovery and activity projection over the owned store.
type State interface {
	Ready() error
	Reconcile(context.Context) (wingd.LocalActivity, error)
	Watch(context.Context, func(wingd.LocalActivity) error) error
}

// Binding gives shared service constructors the elected process's only store handle.
type Binding struct {
	Home       string
	Store      *store.Store
	Tenant     *store.Tenant
	Controller *controller.EngineController
}

// Services binds shared authorization, host execution and local state to one process.
type Services struct {
	Policies store.Policies
	State    State
	HTTP     localhostwire.LocalHTTP
	// Runner supervises the local runner and reports each check to its callback.
	Runner   func(context.Context, wingd.LocalReports) error
	Close    func() error
	Maintain func(context.Context)
	// Retire advances run retention by one bounded pass and reports whether
	// more work is waiting, so the next tick continues it.
	Retire   func(context.Context) bool
	Complete func(context.Context) error
	// Deliver sends run event deliveries until its context ends. It runs in
	// its own worker so a slow receiver never stalls maintenance.
	Deliver func(context.Context) error
	// SealPlaintext runs startup sealing without delaying readiness or ending the controller on completion.
	SealPlaintext func(context.Context)
}

// Config supplies shared service constructors without opening another store.
type Config struct {
	Bind func(context.Context, Binding) (Services, error)
	// StoreOptions configures the owned store before service binding.
	StoreOptions []store.Option
}

// Open constructs LocalRuntimeConfig.Open's store owner under the runtime's election.
func (cfg Config) Open(ctx context.Context, home string) (_ wingd.LocalController, err error) {
	if cfg.Bind == nil {
		return nil, errors.New("wingd: shared local services are required")
	}
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}
	home, err = wingd.HomeDir(home)
	if err != nil {
		return nil, err
	}
	if err := fssecure.EnsureDir(home); err != nil {
		return nil, err
	}
	epoch, err := credentials.LoadOrCreateEpoch(home)
	if err != nil {
		return nil, err
	}
	var services Services
	var binding Binding
	options := append([]store.Option(nil), cfg.StoreOptions...)
	options = append(options, store.WithCredentialEpoch(epoch), store.WithPolicies(func(s *store.Store) (store.Policies, error) {
		tenant, err := s.ForTeam(ctx, store.DefaultTeam)
		if err != nil {
			return store.Policies{}, err
		}
		binding = Binding{Home: home, Store: s, Tenant: tenant, Controller: controller.NewEngineController(s, controller.EngineController{})}
		services, err = cfg.Bind(ctx, binding)
		return services.Policies, err
	}))
	s, err := store.Open(filepath.Join(home, "state.db"), options...) //nolint:contextcheck // safety: Store.Open has no context parameter; election owns initialization.
	if err != nil {
		return nil, errors.Join(err, closeServices(services))
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, closeServices(services), s.Close())
		}
	}()

	if err := s.EnsureCredentialEpoch(ctx); err != nil {
		if errors.Is(err, store.ErrCredentialEpochChanged) {
			err = fmt.Errorf("%w: %s is missing or replaced (a missing file is created afresh); put the original file back, or move state.db aside to start with a fresh local store", err, filepath.Join(home, "credential-epoch"))
		}
		return nil, err
	}
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}
	if services.State == nil || services.HTTP.API == nil || services.HTTP.Dashboard == nil || services.Runner == nil || binding.Controller.RunnerPolicy == nil || binding.Controller.ResolveTenant == nil {
		return nil, errors.New("wingd: local services require state, runner, signed policy and shared HTTP handlers")
	}
	return &localController{State: services.State, services: services, store: s, operator: s.AsOperator(), tenant: binding.Tenant, runsDir: paths.PathsAt(home).RunsDir(), failureLog: failureLog{}}, nil
}

type localController struct {
	State
	failureLog
	services Services
	store    *store.Store
	operator *store.Operator
	tenant   *store.Tenant
	runsDir  string
	mu       sync.Mutex
	// reconciled is set once startup recovery has run; workers and admission cancellation need it.
	reconciled      bool
	quiescence      store.ControllerQuiescence
	storageInterval time.Duration
	running         bool
	closed          bool
	closeErr        error
}

// LocalIdleActivity reads fresh work counts before the controller retires.
func (c *localController) LocalIdleActivity(ctx context.Context) (wingd.LocalActivity, error) {
	return snapshotLocalActivity(ctx, c.tenant)
}

func (c *localController) HTTP() localhostwire.LocalHTTP { return c.services.HTTP }

func (c *localController) Reconcile(ctx context.Context) (wingd.LocalActivity, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.running || c.reconciled {
		return wingd.LocalActivity{}, errors.New("wingd: local reconciliation requires a new controller")
	}
	if delta, err := c.operator.RepairQueueStateCounts(ctx); err != nil {
		slog.Error("queue depth recount failed", "err", err)
	} else if len(delta) != 0 {
		slog.Warn("repaired queue depth counts", "delta", delta)
	}
	// safety: each item commits or rolls back on its own and maintenance retries it, so a failed one never blocks
	// startup. Only here is a failed activity read fatal: there are no earlier counts to stand in for it.
	c.logFailure(ctx, "work recovery sweep", c.sweep(ctx))
	activity, err := c.State.Reconcile(ctx)
	if err != nil {
		return activity, err
	}
	c.logFailure(ctx, "controller run recovery", c.ownRuns(ctx))
	if err := ctx.Err(); err != nil {
		return activity, err
	}
	c.reconciled = true
	return activity, nil
}

// safety: one goroutine owns each log. The map holds when each step last logged.
type failureLog map[string]time.Time

// safety: a persistent failure repeats on every tick, so each step logs at most once a minute.
func (l failureLog) logFailure(ctx context.Context, step string, err error) {
	if err == nil || ctx.Err() != nil || time.Since(l[step]) < time.Minute {
		return
	}
	l[step] = time.Now()
	slog.ErrorContext(ctx, "local maintenance failed; retrying on the next tick", "step", step, "err", err)
}

// ownRuns schedules and recovers controller-dispatched runs; the SQLite store has only this process as its controller.
func (c *localController) ownRuns(ctx context.Context) error {
	return c.quiescence.Sweep(ctx, c.store, maintenanceInterval, c.reconcileOwnedRuns)
}

func (c *localController) reconcileOwnedRuns(ctx context.Context) error {
	var failures error
	for after := ""; ; {
		page, err := c.operator.ReconcileControllerRuns(ctx, after, 500)
		failures = errors.Join(failures, err)
		if len(page) < 500 {
			return failures
		}
		after = page[len(page)-1].RunID
	}
}

func (c *localController) Run(ctx context.Context, reports wingd.LocalReports) error {
	c.mu.Lock()
	if c.closed || c.running || !c.reconciled || reports.Activity == nil || reports.Runner == nil {
		c.mu.Unlock()
		return errors.New("wingd: local workers require reconciled state and activity and runner reporters")
	}
	c.running = true
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.running = false
		c.mu.Unlock()
	}()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	sealingDone := make(chan struct{})
	go func() {
		defer close(sealingDone)
		if c.services.SealPlaintext != nil {
			c.services.SealPlaintext(ctx)
		}
	}()
	defer func() { cancel(); <-sealingDone }()
	workers := 3
	if c.services.Deliver != nil {
		workers++
	}
	if reports.HoldsRun != nil {
		workers++
	}
	results := make(chan error, workers)
	start := func(name string, run func(context.Context) error) {
		go func() {
			err := run(ctx)
			if err == nil && ctx.Err() == nil {
				err = errors.New("stopped unexpectedly")
			}
			if err != nil {
				err = fmt.Errorf("wingd: local %s: %w", name, err)
			}
			results <- err
		}()
	}
	start("queue", func(ctx context.Context) error { return c.services.Runner(ctx, reports) })
	start("activity", func(ctx context.Context) error { return c.State.Watch(ctx, reports.Activity) })
	start("maintenance", func(ctx context.Context) error { return c.maintain(ctx) })
	if c.services.Deliver != nil {
		start("run event delivery", c.services.Deliver)
	}
	if reports.HoldsRun != nil {
		start("checkout cleanup", func(ctx context.Context) error { return c.runCheckoutCleanup(ctx, reports.HoldsRun) })
	}
	var result error
	for range workers {
		result = errors.Join(result, <-results)
		cancel()
	}
	return result
}

const maintenanceInterval = time.Second

func (c *localController) maintain(ctx context.Context) error {
	tick := time.NewTicker(maintenanceInterval)
	defer tick.Stop()
	var nextMaintenance, nextRetirement time.Time
	var storageDone <-chan time.Time
	interval := c.storageInterval
	if interval <= 0 {
		interval = controller.StorageMaintenanceInterval
	}
	ctx, cancel := context.WithCancel(ctx)
	defer func() {
		cancel()
		if storageDone != nil {
			<-storageDone
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return nil
		case completed := <-storageDone:
			storageDone = nil
			nextMaintenance = completed.Add(interval)
		case <-tick.C:
			if ctx.Err() != nil {
				return nil
			}
			c.logFailure(ctx, "controller run recovery", c.ownRuns(ctx))
			c.logFailure(ctx, "work recovery sweep", c.sweep(ctx))
			if c.services.Complete != nil {
				c.logFailure(ctx, "run completion", c.services.Complete(ctx))
			}
			if c.services.Maintain != nil && storageDone == nil && !time.Now().Before(nextMaintenance) {
				storageDone = c.startStorageMaintenance(ctx)
			}
			if c.services.Retire != nil && !time.Now().Before(nextRetirement) && !c.services.Retire(ctx) {
				nextRetirement = time.Now().Add(controller.RunRetirementInterval)
			}
		}
	}
}

func (c *localController) startStorageMaintenance(ctx context.Context) <-chan time.Time {
	// safety: storage and reaping share the SQLite writer. Renew reservations
	// before starting a pass that can hold the writer across renewal ticks. A failed
	// renewal does not cancel the pass, or one bad run would stop storage maintenance.
	c.quiescence = store.ControllerQuiescence{}
	c.logFailure(ctx, "controller run recovery", c.ownRuns(ctx))
	done := make(chan time.Time, 1)
	go func() {
		defer func() { done <- time.Now() }()
		c.services.Maintain(ctx)
	}()
	return done
}

func (c *localController) sweep(ctx context.Context) error {
	const batch = 100
	var failures error
	for {
		units, err := c.operator.ReapUnits(ctx, batch)
		failures = errors.Join(failures, err)
		if len(units) < batch {
			break
		}
	}
	_, err := c.operator.MaintainConcurrency(ctx)
	return errors.Join(failures, err)
}

func (c *localController) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running {
		return errors.New("wingd: local workers must join before store close")
	}
	if !c.closed {
		c.closed = true
		c.closeErr = errors.Join(closeServices(c.services), c.store.Close())
	}
	return c.closeErr
}

func closeServices(services Services) error {
	if services.Close != nil {
		return services.Close()
	}
	return nil
}
