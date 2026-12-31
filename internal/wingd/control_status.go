package wingd

import (
	"os"

	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// safety: admission holds mu across store saves, so the status and probe routes read this copy instead; every write
// to a mirrored field republishes it under mu.
type controlState struct {
	draining, shuttingDown bool
	activity               LocalActivity
	dashboardConns         int
	runnerState            string
	runnerErr              *apierr.Error
}

func (d *Daemon) publishControlLocked() {
	d.control.Store(&controlState{
		draining: d.draining, shuttingDown: d.shuttingDown,
		activity: d.localActivity, dashboardConns: d.dashboardConns,
		runnerState: d.runnerState, runnerErr: d.runnerErr,
	})
}

func (d *Daemon) controlState() controlState {
	if state := d.control.Load(); state != nil {
		return *state
	}
	return controlState{}
}

func (d *Daemon) localStatus(session *localRuntimeSession) LocalStatus {
	// safety: readiness is read before the snapshot, so a drain that began before the controller became ready is never
	// reported as running.
	ready := session.ready.Load()
	state := d.controlState()
	activity := state.activity
	activity.DashboardConnections += state.dashboardConns
	status := LocalStatus{
		Running: ready && !state.shuttingDown && !state.draining, Stopping: state.shuttingDown || state.draining,
		PID: os.Getpid(), Version: d.cfg.Version, Activity: activity, DashboardURL: session.logins.servingOrigin(),
		Runner: state.runnerState, RunnerError: state.runnerErr,
	}
	if status.Runner == "" {
		status.Runner = LocalRunnerStarting
	}
	if err := session.dashboardErr.Load(); err != nil {
		status.DashboardError = (*err).Error()
	}
	return status
}
