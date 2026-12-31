package wingd

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os/user"
	"strings"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/paths"
)

const (
	privateControllerIdle = 20 * time.Minute
	// perf: a job start waits for this read.
	burstHistoryLimit = 10 * time.Millisecond
)

type idleClient struct {
	background bool
	classified bool
}
type idleConnectionKey struct{}

func (r *localRuntime) privateIdleExit(ctx context.Context, session *localRuntimeSession) bool {
	home, err := r.accountHome()
	if err != nil {
		session.daemon.cfg.logf("cannot read the account home for %s; idle exit disabled: %v", r.layout.home, err)
		return false
	}
	if home == "" || paths.PathsAt(r.layout.home).IsDefaultForHome(home) || session.standalone {
		return false
	}
	if r.cfg.Installed != nil {
		installed, err := r.cfg.Installed(ctx)
		if err != nil {
			session.daemon.cfg.logf("cannot inspect installed controller for %s; idle exit disabled: %v", r.layout.home, err)
			return false
		}
		if installed {
			return false
		}
	}
	session.daemon.idleMu.Lock()
	session.daemon.idleSince = time.Now()
	session.daemon.idleMu.Unlock()
	return true
}

func (d *Daemon) watchPrivateIdle(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.quit:
			return
		case <-tick.C:
		}
		d.mu.Lock()
		d.idleMu.Lock()
		busy := d.privateIdleBusyLocked(true)
		// safety: a new polling socket must not reset idle time before its background request is identified.
		if d.privateIdleBusyLocked(false) {
			d.idleSince = time.Now()
		}
		expired := !busy && time.Since(d.idleSince) >= privateControllerIdle && !d.draining && !d.shuttingDown
		d.idleMu.Unlock()
		d.mu.Unlock()
		if !expired {
			continue
		}
		if source, ok := d.cfg.Runs.(interface {
			LocalIdleActivity(context.Context) (LocalActivity, error)
		}); ok {
			activity, err := source.LocalIdleActivity(ctx)
			if err != nil {
				d.cfg.logf("cannot read local activity for %s; idle exit postponed: %v", d.layout.home, err)
			}
			if err != nil || activity != (LocalActivity{}) {
				d.idleMu.Lock()
				d.idleSince = time.Now()
				d.idleMu.Unlock()
				continue
			}
		}
		d.mu.Lock()
		d.idleMu.Lock()
		// safety: requests and activity reports can arrive while the store snapshot is read.
		if d.draining || d.shuttingDown || d.privateIdleBusyLocked(true) || time.Since(d.idleSince) < privateControllerIdle {
			d.idleMu.Unlock()
			d.mu.Unlock()
			continue
		}
		d.draining = true
		d.idleRetiring = true
		d.publishControlLocked()
		d.idleMu.Unlock()
		d.mu.Unlock()
		if d.cfg.Logf != nil {
			d.cfg.logf("private controller idle exit: home=%s idle=%s", d.layout.home, privateControllerIdle)
		} else {
			slog.Info("private controller idle exit", "home", d.layout.home, "idle", privateControllerIdle)
		}
		if err := d.retireLocalRunner(ctx); err != nil {
			var held *runnerHoldsWork
			if errors.As(err, &held) {
				d.finishDrainAfterRunner(context.WithoutCancel(ctx), held.instance)
				return
			}
			d.cfg.logf("private controller runner retirement failed: %v", err)
			d.resumePrivateIdle()
			continue
		}
		d.finishGracefulDrain("private home idle")
		return
	}
}

func idleRunnerRequest(path string) bool {
	return path == "/api/v1/runners/claim" || path == controllerHTTPPath+"probe" || path == localRunnerPath || strings.HasPrefix(path, localRunnerPath+"/")
}

func (d *Daemon) serveIdleAPI(ctx context.Context, listener net.Listener, local localhostwire.LocalHTTP) error {
	history := d.cfg.admissionPolicy().burstEnabled()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connection, _ := r.Context().Value(idleConnectionKey{}).(net.Conn)
		background := idleRunnerRequest(r.URL.Path)
		d.idleMu.Lock()
		client := d.idleClients[connection]
		client.background, client.classified = background, true
		d.idleClients[connection] = client
		if !background {
			d.idleSince = time.Now()
		}
		retiring := d.idleRetiring
		d.idleMu.Unlock()
		if retiring && r.URL.Path == "/api/v1/runners/claim" {
			writeLocalRunnerFailure(w, errControllerStopping)
			return
		}
		local.API.ServeHTTP(w, r)
	})
	return serveLocalHTTP(ctx, localAPIListener{listener}, handler, func(ctx context.Context, connection net.Conn) context.Context {
		ctx = localhostwire.WithLocalSocketPeer(ctx, connection.(authenticatedAPIConn).PeerIdentity())
		if history {
			ctx = localhostwire.WithLocalBurstHistory(ctx, burstHistoryLimit)
		}
		return context.WithValue(context.WithValue(ctx, socketPeerContextKey{}, true), idleConnectionKey{}, connection)
	}, nil, 0, func(connection net.Conn, state http.ConnState) {
		d.idleMu.Lock()
		defer d.idleMu.Unlock()
		if d.idleClients == nil {
			d.idleClients = make(map[net.Conn]idleClient)
		}
		switch state {
		case http.StateNew:
			d.idleClients[connection] = idleClient{}
		case http.StateClosed, http.StateHijacked:
			if client := d.idleClients[connection]; client.classified && !client.background {
				d.idleSince = time.Now()
			}
			delete(d.idleClients, connection)
		}
	})
}

// safety: callers hold mu and idleMu.
func (d *Daemon) privateIdleBusyLocked(includeUnclassified bool) bool {
	if d.localActivity != (LocalActivity{}) || d.dashboardConns > 0 || len(d.conns) > 0 {
		return true
	}
	for _, client := range d.idleClients {
		if !client.background && (includeUnclassified || client.classified) {
			return true
		}
	}
	return false
}

func localAccountHome() (string, error) {
	account, err := user.Current()
	if err != nil {
		return "", err
	}
	return account.HomeDir, nil
}

func (d *Daemon) resumePrivateIdle() bool {
	d.runnerChanges.lock()
	defer d.runnerChanges.unlock()
	d.mu.Lock()
	defer d.mu.Unlock()
	d.idleMu.Lock()
	defer d.idleMu.Unlock()
	if !d.idleRetiring || d.shuttingDown {
		return false
	}
	// safety: resumed service may replace the runner before the next retirement attempt.
	d.retiringRunner = nil
	if registry, ok := d.cfg.Runs.(LocalRunnerStore); ok {
		registry.SetRetiringLocalRunner("")
	}
	d.draining = false
	d.publishControlLocked()
	d.idleRetiring = false
	d.idleSince = time.Now()
	return true
}
