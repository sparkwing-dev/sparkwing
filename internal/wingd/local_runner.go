package wingd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

const localRunnerPath = "/api/v1/local/runners"

// LocalRunnerRetireWait bounds explicit local runner shutdown. Runners holding
// jobs keep running past this bound and finish against the next controller.
const LocalRunnerRetireWait = 5 * time.Second

type runnerWake struct {
	mu      sync.Mutex
	changed chan struct{}
}

func (w *runnerWake) subscribe() <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.changed == nil {
		w.changed = make(chan struct{})
	}
	return w.changed
}

func (w *runnerWake) notify() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.changed != nil {
		close(w.changed)
	}
	w.changed = make(chan struct{})
}

// LocalRunnerProcessAlive checks the recorded process incarnation, excluding exited processes.
// Inspection errors leave the identity unknown rather than declaring its process dead.
func LocalRunnerProcessAlive(instance localhostwire.LocalRunnerInstance) (bool, error) {
	birth, err := admissionProcessBirth(instance.PID)
	if errors.Is(err, procgroup.ErrProcessAbsent) {
		return false, nil
	}
	return err == nil && birth == instance.ProcessBirth, err
}

// LocalRunnerStore persists process instances and arbitrates activation with claims.
type LocalRunnerStore interface {
	ActiveLocalRunner(context.Context, string) (localhostwire.LocalRunnerInstance, error)
	RegisterLocalRunner(context.Context, string, localhostwire.LocalRunnerInstance) (localhostwire.LocalRunnerInstance, error)
	ReadLocalRunner(context.Context, string, string) (localhostwire.LocalRunnerInstance, error)
	ActivateLocalRunner(context.Context, string, string) error
	DrainLocalRunner(context.Context, string, string) error
	StopLocalRunner(context.Context, string, string) error
	SetRetiringLocalRunner(string)
	RetiringLocalRunnerHoldsRun(context.Context, string) (bool, error)
}

func (d *Daemon) localRunnerHTTP(next http.Handler) http.Handler {
	subscribe, notify := d.runnerWake.subscribe, d.runnerWake.notify
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != localRunnerPath && !strings.HasPrefix(r.URL.Path, localRunnerPath+"/") {
			next.ServeHTTP(w, r)
			return
		}
		peer, verified := localhostwire.LocalPeer(r.Context())
		owner, err := controllerPeerIdentity()
		if !verifiedSocketPeer(r.Context()) || !verified || err != nil {
			writeLoginFailure(w, &apierr.Error{Code: hosterr.Unauthenticated, Message: "runner lifecycle requires a verified local socket peer"})
			return
		}
		subject, err := LocalSubject(peer, owner)
		if err != nil {
			writeLoginFailure(w, &apierr.Error{Code: hosterr.Forbidden, Message: err.Error()})
			return
		}
		registry, ok := d.cfg.Runs.(LocalRunnerStore)
		if !ok {
			writeLoginFailure(w, &apierr.Error{Code: hosterr.Unavailable, Message: "local runner persistence is unavailable"})
			return
		}
		if r.URL.Path == localRunnerPath && r.Method == http.MethodGet && r.URL.Query().Get("state") == "active" {
			// safety: a stopping controller must not hand its supervisor a reason to start a runner it then abandons.
			if d.isDraining() {
				writeLocalRunnerFailure(w, errControllerStopping)
				return
			}
			instance, err := registry.ActiveLocalRunner(r.Context(), subject)
			if err != nil {
				writeLocalRunnerFailure(w, err)
				return
			}
			writeAdmissionJSON(w, instance)
			return
		}
		if r.URL.Path == localRunnerPath && r.Method == http.MethodPost {
			release, ok := d.admitRunnerChange()
			if !ok {
				writeLocalRunnerFailure(w, errControllerStopping)
				return
			}
			instance, err := registerLocalRunnerHTTP(w, r, registry, subject, peer)
			if err == nil {
				d.launchedRunners = slices.DeleteFunc(d.launchedRunners, func(launched localhostwire.LocalRunnerInstance) bool { return launched.ID == instance.ID })
			}
			release()
			if err != nil {
				writeLocalRunnerFailure(w, err)
				return
			}
			notify()
			writeAdmissionJSON(w, instance)
			return
		}
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, localRunnerPath+"/"), "/")
		if len(parts) == 1 && validLocalRunnerID(parts[0]) && r.Method == http.MethodGet {
			instance, err := watchLocalRunnerHTTP(r.Context(), registry, subject, parts[0], r.URL.Query().Get("wait_state"), subscribe)
			if err != nil {
				writeLocalRunnerFailure(w, err)
				return
			}
			writeAdmissionJSON(w, instance)
			return
		}
		if len(parts) != 2 || !validLocalRunnerID(parts[0]) || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		switch parts[1] {
		case "activate":
			release, ok := d.admitRunnerChange()
			if !ok {
				writeLocalRunnerFailure(w, errControllerStopping)
				return
			}
			err = registry.ActivateLocalRunner(r.Context(), subject, parts[0])
			release()
		case "drain":
			err = registry.DrainLocalRunner(r.Context(), subject, parts[0])
		case "stop":
			err = registry.StopLocalRunner(r.Context(), subject, parts[0])
		default:
			http.NotFound(w, r)
			return
		}
		if err != nil {
			writeLocalRunnerFailure(w, err)
			return
		}
		notify()
		writeAdmissionJSON(w, struct{}{})
	})
}

// safety: the drain lands while the API still answers, so the runner sees it, records its stop and revokes its
// token before exiting; a runner that outlives its controller cannot. Restart skips this because runners and
// their jobs outlive controller restarts.
func (d *Daemon) retireLocalRunner(ctx context.Context) error {
	registry, ok := d.cfg.Runs.(LocalRunnerStore)
	if !ok {
		return nil
	}
	subject, err := CurrentLocalSubject()
	if err != nil {
		return err
	}
	d.runnerChanges.lock()
	instance := d.retiringRunner
	if instance != nil {
		alive, err := LocalRunnerProcessAlive(*instance)
		if err != nil || !alive {
			if err == nil {
				d.retiringRunner = nil
			}
			d.runnerChanges.unlock()
			return err
		}
	}
	if instance == nil {
		var active localhostwire.LocalRunnerInstance
		active, err = registry.ActiveLocalRunner(ctx, subject)
		if err == nil {
			// safety: the persisted drain removes this incarnation from active discovery.
			instance = &active
			d.retiringRunner = instance
		}
	}
	var failure *apierr.Error
	if err == nil {
		registry.SetRetiringLocalRunner(instance.ID)
		err = registry.DrainLocalRunner(ctx, subject, instance.ID)
	}
	d.runnerChanges.unlock()
	if instance == nil && errors.As(err, &failure) && failure.Code == apierr.NotFound {
		return nil
	}
	if err != nil {
		return err
	}
	d.runnerWake.notify()
	ctx, cancel := context.WithTimeout(ctx, LocalRunnerRetireWait)
	defer cancel()
	for {
		alive, err := LocalRunnerProcessAlive(*instance)
		if err != nil {
			return err
		}
		if !alive {
			d.runnerChanges.lock()
			if d.retiringRunner == instance {
				d.retiringRunner = nil
			}
			d.runnerChanges.unlock()
			return nil
		}
		select {
		case <-ctx.Done():
			return &runnerHoldsWork{instance: *instance, cause: ctx.Err()}
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// safety: carries the held runner so the stop can finish once that process exits.
type runnerHoldsWork struct {
	instance localhostwire.LocalRunnerInstance
	cause    error
}

func (e *runnerHoldsWork) Error() string {
	return fmt.Sprintf("local runner %s (pid %d) is still finishing held work: %v", e.instance.ID, e.instance.PID, e.cause)
}

func (e *runnerHoldsWork) Unwrap() error { return e.cause }

func (e *runnerHoldsWork) failure() *apierr.Error {
	return &apierr.Error{
		Code:    hosterr.Unavailable,
		Message: fmt.Sprintf("local runner %s (pid %d) is still finishing held work; the local controller stops on its own once that runner exits", e.instance.ID, e.instance.PID),
		Hint: "Until then, other sparkwing commands, `sparkwing runs cancel` included, wait briefly and fail with " +
			"\"the local controller is still stopping\". `sparkwing daemon status` reports stopped once the work finishes. " +
			"To abandon the held work now, run `sparkwing daemon stop --force`.",
	}
}

// safety: a stop that outlasted its wait leaves the controller draining with a runner that still needs it to accept
// results; finishing here once that runner exits spares the user a second stop and later commands a wedged controller.
func (d *Daemon) finishDrainAfterRunner(ctx context.Context, instance localhostwire.LocalRunnerInstance) {
	d.finishDrainWithProbe(ctx, instance, LocalRunnerProcessAlive)
}

func (d *Daemon) finishDrainWithProbe(ctx context.Context, instance localhostwire.LocalRunnerInstance, alive func(localhostwire.LocalRunnerInstance) (bool, error)) {
	d.runnerChanges.lock()
	if d.finishingDrain {
		d.runnerChanges.unlock()
		return
	}
	d.finishingDrain = true
	d.runnerChanges.unlock()
	go func() {
		for {
			changed := d.runnerWake.subscribe()
			running, err := alive(instance)
			if err != nil && d.resumePrivateIdle() {
				d.runnerChanges.lock()
				d.finishingDrain = false
				d.runnerChanges.unlock()
				d.cfg.logf("private controller runner retirement failed: %v", err)
				go d.watchPrivateIdle(ctx)
				return
			}
			if err == nil && !running {
				break
			}
			select {
			case <-d.quit:
				return
			case <-changed:
			case <-time.After(time.Second):
			}
		}
		if err := d.retireLocalRunner(ctx); err != nil {
			d.runnerChanges.lock()
			d.finishingDrain = false
			d.runnerChanges.unlock()
			d.cfg.logf("local controller stop is incomplete after runner %s exited: %v", instance.ID, err)
			if d.resumePrivateIdle() {
				go d.watchPrivateIdle(ctx)
			}
			return
		}
		d.finishGracefulDrain("drain")
	}()
}

var errControllerStopping = &apierr.Error{Code: hosterr.Unavailable, Message: "the local controller is stopping"}

func (d *Daemon) isDraining() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.draining
}

// safety: a draining runner exits only after its held runs finish, so refusing their jobs would wedge the stop.
func (d *Daemon) drainRefuses(ctx context.Context, draining bool, run wingwire.RunID) (bool, error) {
	registry, ok := d.cfg.Runs.(LocalRunnerStore)
	if !draining || !ok {
		return draining, nil
	}
	held, err := registry.RetiringLocalRunnerHoldsRun(ctx, string(run))
	return !held, err
}

// safety: registration and activation hold runnerChanges through persistence and check draining under it, so a
// retirement, which drains while holding it after draining is set, sees every change that passed and refuses the rest.
func (d *Daemon) admitRunnerChange() (func(), bool) {
	d.runnerChanges.lock()
	if d.isDraining() {
		d.runnerChanges.unlock()
		return nil, false
	}
	return d.runnerChanges.unlock, true
}

// safety: a one-slot channel rather than a mutex, so testing/synctest can see a waiter as durably blocked.
type runnerGate struct {
	once sync.Once
	slot chan struct{}
}

func (g *runnerGate) lock() {
	g.once.Do(func() { g.slot = make(chan struct{}, 1) })
	g.slot <- struct{}{}
}

func (g *runnerGate) unlock() { <-g.slot }

func validLocalRunnerID(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.ContainsAny(id, "/\\?#\x00\r\n")
}

func registerLocalRunnerHTTP(w http.ResponseWriter, r *http.Request, registry LocalRunnerStore, subject string, peer localhostwire.LocalPeerIdentity) (localhostwire.LocalRunnerInstance, error) {
	var instance localhostwire.LocalRunnerInstance
	if !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		return instance, &apierr.Error{Code: apierr.BadRequest, Message: "runner registration requires application/json"}
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxFrame))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&instance); err != nil {
		return instance, &apierr.Error{Code: apierr.BadRequest, Message: fmt.Sprintf("decode runner registration: %v", err)}
	}
	if decoder.Decode(new(any)) != io.EOF {
		return instance, &apierr.Error{Code: apierr.BadRequest, Message: "runner registration requires one JSON object and nothing after it"}
	}
	if !validLocalRunnerID(instance.ID) || instance.PID <= 0 || instance.ProcessBirth == "" || instance.State != "" || instance.Machine != "" {
		return instance, &apierr.Error{Code: apierr.BadRequest, Message: fmt.Sprintf("runner registration requires one process identity and no lifecycle state; got id %q, pid %d, process birth %q, state %q and machine %q", instance.ID, instance.PID, instance.ProcessBirth, instance.State, instance.Machine)}
	}
	if err := verifyAdmissionProcess(peer, instance.PID, instance.ProcessBirth); err != nil {
		return instance, &apierr.Error{Code: hosterr.Forbidden, Message: fmt.Sprintf("runner process identity cannot be verified: %v", err)}
	}
	return registry.RegisterLocalRunner(r.Context(), subject, instance)
}

func watchLocalRunnerHTTP(ctx context.Context, registry LocalRunnerStore, subject, id, previous string, subscribe func() <-chan struct{}) (localhostwire.LocalRunnerInstance, error) {
	if previous != "" && previous != "registered" && previous != "active" && previous != "draining" && previous != "stopped" {
		return localhostwire.LocalRunnerInstance{}, &apierr.Error{Code: apierr.BadRequest, Message: "unknown runner lifecycle state"}
	}
	timer := time.NewTimer(admissionPollDuration)
	defer timer.Stop()
	for {
		changed := subscribe()
		instance, err := registry.ReadLocalRunner(ctx, subject, id)
		if err != nil || previous == "" || instance.State != previous {
			return instance, err
		}
		select {
		case <-changed:
		case <-timer.C:
			return instance, nil
		case <-ctx.Done():
			return localhostwire.LocalRunnerInstance{}, ctx.Err()
		}
	}
}

func writeLocalRunnerFailure(w http.ResponseWriter, err error) {
	var failure *apierr.Error
	if !errors.As(err, &failure) {
		failure = &apierr.Error{Code: hosterr.Internal, Message: err.Error()}
	}
	writeLoginFailure(w, failure)
}
