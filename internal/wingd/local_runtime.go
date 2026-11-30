package wingd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/originguard"
)

// LocalController supplies the owned store, workers and authorized HTTP handlers to the local process.
type LocalController interface {
	RunStore
	Reconcile(context.Context) (LocalActivity, error)
	Run(context.Context, LocalReports) error
	HTTP() localhostwire.LocalHTTP
	Close() error
}

// LocalRuntimeConfig binds an in-process controller to one home and admission policy.
// Open runs only under the home's election lock. It must clean up partial opens on error.
// Admission.Runs and Admission.ServeAPI are supplied by Open and must be unset.
type LocalRuntimeConfig struct {
	Admission Config
	Dashboard DashboardSettings
	Open      func(context.Context, string) (LocalController, error)
	// Installed reports whether this home has a persistent login service.
	Installed func(context.Context) (bool, error)
}

type localRuntime struct {
	cfg         LocalRuntimeConfig
	layout      layout
	listen      func(network, address string) (net.Listener, error)
	accountHome func() (string, error)
	now         func() time.Time
	mu          sync.Mutex
	change      chan struct{}
	run         *localRuntimeSession
}

type localRuntimeSession struct {
	standalone   bool
	daemon       *Daemon
	cancel       context.CancelFunc
	done         chan struct{}
	ready        bool
	err          error
	logins       *dashboardLogins
	dashboardErr error
}

// NewLocalRuntime constructs the elected local process used by LocalLifecycle.
// Unless Standalone, every Run binds the dashboard at cfg.Dashboard.Address,
// DefaultDashboardAddress when empty.
// Another process's election is refused without opening its store.
func NewLocalRuntime(cfg LocalRuntimeConfig) (LocalRuntime, error) {
	if cfg.Open == nil || cfg.Admission.Runs != nil || cfg.Admission.ServeAPI != nil {
		return nil, errors.New("wingd: local runtime requires one elected controller factory")
	}
	lay, err := daemonLayout(cfg.Admission.Home)
	if err != nil {
		return nil, err
	}
	cfg.Admission.Home = lay.home
	if cfg.Dashboard.Address == "" {
		cfg.Dashboard.Address = DefaultDashboardAddress
	}
	return &localRuntime{cfg: cfg, layout: lay, accountHome: localAccountHome, change: make(chan struct{})}, nil
}

func (r *localRuntime) Run(ctx context.Context, opts LocalStartOptions) (err error) {
	home, err := HomeDir(opts.Home)
	if err != nil {
		return err
	}
	if home != r.layout.home {
		return errors.New("wingd: runtime is bound to another home")
	}
	if opts.Version == "" {
		return errors.New("wingd: local controller version is required")
	}
	cfg := r.cfg.Admission
	cfg.Version = opts.Version
	d, err := New(cfg)
	if err != nil {
		return err
	}
	if r.listen != nil {
		d.listen = func(path string) (net.Listener, error) { return r.listen("unix", path) }
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	session, err := r.begin(d, cancel)
	if err != nil {
		return err
	}
	session.standalone = opts.Standalone
	defer func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		session.err = err
		close(session.done)
		r.changed()
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	won, err := d.elect()
	if err != nil {
		return err
	}
	if !won {
		return ErrNotElected
	}
	defer d.releaseLock()
	controller, err := r.cfg.Open(ctx, home)
	if err != nil {
		return err
	}
	if controller == nil {
		return errors.New("wingd: controller factory returned no controller")
	}
	defer func() { err = errors.Join(err, controller.Close()) }()
	activity, err := controller.Reconcile(ctx)
	if err != nil {
		return fmt.Errorf("wingd: reconcile local runs: %w", err)
	}
	if err := controller.Ready(); err != nil {
		return err
	}
	if err := d.setLocalActivity(activity); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	d.cfg.Runs = controller
	if admission, ok := controller.(interface {
		SetAdmissionCancellation(func(context.Context, string) error)
	}); ok {
		admission.SetAdmissionCancellation(d.cancelCommittedRunAdmission)
	}
	d.localControl = func() LocalStatus { return r.control(session) }
	return r.serve(ctx, session, controller, !opts.Standalone)
}

func (r *localRuntime) begin(d *Daemon, cancel context.CancelFunc) (*localRuntimeSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.run != nil {
		select {
		case <-r.run.done:
		default:
			return nil, errors.New("wingd: local runtime is already starting or running")
		}
	}
	r.run = &localRuntimeSession{daemon: d, cancel: cancel, done: make(chan struct{}), logins: newDashboardLogins(r.now)}
	r.changed()
	return r.run, nil
}

func (r *localRuntime) changed() {
	close(r.change)
	r.change = make(chan struct{})
}

func (r *localRuntime) serve(ctx context.Context, session *localRuntimeSession, controller LocalController, bindDashboard bool) error {
	d := session.daemon
	// safety: hosts release admission through api.sock while their workers join.
	d.managedAPI = true
	defer d.startAdmissionProjection(ctx)()
	apiCtx, stopAPI := context.WithCancel(context.WithoutCancel(ctx))
	defer stopAPI()
	var workers sync.WaitGroup
	var failuresMu sync.Mutex
	var failures error
	stopping := func() bool {
		d.mu.Lock()
		draining := d.draining
		d.mu.Unlock()
		if draining {
			return true
		}
		select {
		case <-d.quit:
			return true
		default:
			return ctx.Err() != nil
		}
	}
	serve := func(name string, run func() error) {
		err := run()
		stopped := stopping()
		if err == nil && !stopped {
			err = fmt.Errorf("wingd: %s stopped unexpectedly", name)
		}
		if err != nil && !(stopped && localShutdownError(err)) {
			failuresMu.Lock()
			failures = errors.Join(failures, fmt.Errorf("wingd: %s: %w", name, err))
			failuresMu.Unlock()
			session.cancel()
		}
	}
	logins := session.logins
	apiReady := make(chan struct{})
	d.cfg.ServeAPI = func(_ context.Context, ln net.Listener) {
		serve("controller API", func() error {
			local := controller.HTTP()
			local.API = d.admissionHTTP(d.localRunnerHTTP(d.controllerHTTP(logins.socketRoutes(local.API))))
			return d.serveIdleAPI(apiCtx, &readyListener{Listener: ln, ready: apiReady}, local)
		})
	}
	dashboardReady := make(chan struct{})
	if bindDashboard {
		r.bindDashboard(ctx, session, controller, &workers, dashboardReady, serve)
	} else {
		close(dashboardReady)
	}
	workers.Go(func() {
		select {
		case <-d.quit:
			session.cancel()
		case <-ctx.Done():
		}
	})
	daemonDone := make(chan error, 1)
	go func() {
		daemonDone <- d.runElected(ctx)
		session.cancel()
	}()
	for _, ready := range []<-chan struct{}{d.Ready(), apiReady, dashboardReady} {
		select {
		case <-ready:
		case <-ctx.Done():
		}
	}
	if r.privateIdleExit(ctx, session) {
		workers.Go(func() { d.watchPrivateIdle(ctx) })
	}
	r.mu.Lock()
	if ctx.Err() == nil {
		session.ready = true
		workers.Go(func() {
			serve("controller workers", func() error {
				return controller.Run(ctx, LocalReports{Activity: d.setLocalActivity, Runner: d.reportLocalRunner})
			})
		})
		r.changed()
	}
	r.mu.Unlock()
	err := <-daemonDone
	session.cancel()
	workers.Wait()
	stopAPI()
	// safety: API handlers must finish before their backing store closes.
	if d.apiDone != nil {
		<-d.apiDone
	}
	d.mu.Lock()
	d.apiLn = nil
	d.mu.Unlock()
	d.removeSockets()
	if errors.Is(err, context.Canceled) && ctx.Err() != nil {
		err = nil
	}
	failuresMu.Lock()
	defer failuresMu.Unlock()
	return errors.Join(err, failures)
}

// safety: a taken port must not stop runs, so admission keeps serving and status reports the bind error. A taken
// port is never swapped for another, since bookmarks and port forwards name this address.
func (r *localRuntime) bindDashboard(ctx context.Context, session *localRuntimeSession, controller LocalController, workers *sync.WaitGroup, ready chan struct{}, serve func(string, func() error)) {
	d, settings := session.daemon, r.cfg.Dashboard
	listen := r.listen
	if listen == nil {
		listen = func(network, address string) (net.Listener, error) {
			return (&net.ListenConfig{}).Listen(ctx, network, address)
		}
	}
	ln, err := listen("tcp", settings.Address)
	if err != nil {
		err = fmt.Errorf("dashboard listen on %s: %w", settings.Address, err)
		d.cfg.logf("wingd: %v; runs continue without the dashboard", err)
		r.mu.Lock()
		session.dashboardErr = err
		r.mu.Unlock()
		close(ready)
		return
	}
	session.logins.serving("http://"+ln.Addr().String(), settings.AllowedHosts)
	handler := guardDashboard(controller.HTTP(), ln.Addr().String(), session.logins, settings.ReadOnly)
	workers.Go(func() {
		defer func() {
			if err := ln.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				d.cfg.logf("wingd: close dashboard listener: %v", err)
			}
		}()
		serve("dashboard", func() error {
			return ServeLocalHTTP(ctx, &readyListener{Listener: ln, ready: ready}, handler, nil, d.dashboardConnection)
		})
	})
}

func localShutdownError(err error) bool {
	if err == context.Canceled || err == net.ErrClosed {
		return true
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, part := range joined.Unwrap() {
			if !localShutdownError(part) {
				return false
			}
		}
		return true
	}
	if cause := errors.Unwrap(err); cause != nil {
		return localShutdownError(cause)
	}
	return false
}

type readyListener struct {
	net.Listener
	ready chan struct{}
	once  sync.Once
}

func (l *readyListener) Accept() (net.Conn, error) {
	l.once.Do(func() { close(l.ready) })
	return l.Listener.Accept()
}

func (r *localRuntime) AwaitReady(ctx context.Context) (LocalStatus, error) {
	var session *localRuntimeSession
	for {
		if err := ctx.Err(); err != nil {
			return LocalStatus{}, err
		}
		r.mu.Lock()
		change := r.change
		if session == nil && r.run != nil {
			select {
			case <-r.run.done:
			default:
				session = r.run
			}
		}
		if session != nil {
			select {
			case <-session.done:
				err := session.err
				r.mu.Unlock()
				if err == nil {
					err = errors.New("wingd: local controller stopped")
				}
				return LocalStatus{}, err
			default:
			}
			if session.ready {
				r.mu.Unlock()
				return r.Status(ctx)
			}
		}
		r.mu.Unlock()
		select {
		case <-change:
		case <-ctx.Done():
			return LocalStatus{}, ctx.Err()
		}
	}
}

func (r *localRuntime) Status(ctx context.Context) (LocalStatus, error) {
	if err := ctx.Err(); err != nil {
		return LocalStatus{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.run == nil {
		return LocalStatus{}, nil
	}
	select {
	case <-r.run.done:
		if errors.Is(r.run.err, errLocalStoreIncompatible) {
			return LocalStatus{}, r.run.err
		}
		return LocalStatus{}, nil
	default:
	}
	return r.statusLocked(r.run), nil
}

func (r *localRuntime) statusLocked(session *localRuntimeSession) LocalStatus {
	d := session.daemon
	d.mu.Lock()
	defer d.mu.Unlock()
	activity := d.localActivity
	activity.DashboardConnections += d.dashboardConns
	status := LocalStatus{
		Running: session.ready && !d.shuttingDown && !d.draining, Stopping: d.shuttingDown || d.draining,
		PID: os.Getpid(), Version: d.cfg.Version, Activity: activity, DashboardURL: session.logins.servingOrigin(),
		Runner: d.runnerState, RunnerError: d.runnerErr,
	}
	if status.Runner == "" {
		status.Runner = LocalRunnerStarting
	}
	if session.dashboardErr != nil {
		status.DashboardError = session.dashboardErr.Error()
	}
	return status
}

func (r *localRuntime) control(session *localRuntimeSession) LocalStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.statusLocked(session)
}

func (r *localRuntime) Drain(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	session := r.run
	if session == nil {
		r.mu.Unlock()
		return nil
	}
	select {
	case <-session.done:
		r.mu.Unlock()
		return session.err
	default:
	}
	ready := session.ready
	if ready {
		session.daemon.markDraining()
	}
	r.mu.Unlock()
	// safety: standalone owns the runner too; retire it while its controller still answers.
	if ready && session.standalone {
		if err := session.daemon.retireLocalRunner(ctx); err != nil {
			return err
		}
	}
	session.cancel()
	select {
	case <-session.done:
		return session.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// safety: TCP carries no peer identity, so only the dashboard's own
// origin may reach it, and only with a session from a link api.sock minted; a
// rebound DNS name or another site's page is refused before the session check.
func guardDashboard(local localhostwire.LocalHTTP, addr string, logins *dashboardLogins, readOnly bool) http.Handler {
	if local.Dashboard == nil {
		return nil
	}
	dashboard := local.Dashboard
	if readOnly {
		dashboard = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
				local.Dashboard.ServeHTTP(w, r)
			default:
				http.Error(w, "forbidden: the dashboard is read-only", http.StatusForbidden)
			}
		})
	}
	return originguard.Guard(logins.gate(dashboard, local.Shell), originguard.NewPolicy(addr, !originguard.LoopbackHost(addr), logins.allowedOrigins()))
}
