package wingd

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
)

func lockedLocalStatus(r *localRuntime) LocalStatus {
	session := r.run
	d := session.daemon
	d.mu.Lock()
	defer d.mu.Unlock()
	activity := d.localActivity
	activity.DashboardConnections += d.dashboardConns
	status := LocalStatus{
		Running: session.ready.Load() && !d.shuttingDown && !d.draining, Stopping: d.shuttingDown || d.draining,
		PID: os.Getpid(), Version: d.cfg.Version, Activity: activity, DashboardURL: session.logins.servingOrigin(),
		Runner: d.runnerState, RunnerError: d.runnerErr,
	}
	if status.Runner == "" {
		status.Runner = LocalRunnerStarting
	}
	if err := session.dashboardErr.Load(); err != nil {
		status.DashboardError = (*err).Error()
	}
	return status
}

func TestControllerStatusFollowsEveryStateChange(t *testing.T) {
	f := &runtimeControllerFixture{}
	r := newRuntimeFixture(t, f)
	if _, err := NewLocalLifecycle(r, nil).EnsureStarted(t.Context(), LocalStartOptions{Home: f.home, Version: "v1"}); err != nil {
		t.Fatal(err)
	}
	d := r.run.daemon
	check := func(step string, want func(LocalStatus) bool) {
		t.Helper()
		served := d.localControl()
		locked := lockedLocalStatus(r)
		if served.Running != locked.Running || served.Stopping != locked.Stopping || served.Activity != locked.Activity ||
			served.Runner != locked.Runner || served.RunnerError != locked.RunnerError || served.DashboardURL != locked.DashboardURL ||
			served.DashboardError != locked.DashboardError || served.Version != locked.Version || served.PID != locked.PID {
			t.Fatalf("%s: served status %+v, locked state %+v", step, served, locked)
		}
		if !want(served) {
			t.Fatalf("%s: status %+v", step, served)
		}
		draining, shuttingDown := d.controlState().draining, d.controlState().shuttingDown
		d.mu.Lock()
		lockedDraining, lockedShutdown := d.draining, d.shuttingDown
		d.mu.Unlock()
		if draining != lockedDraining || shuttingDown != lockedShutdown {
			t.Fatalf("%s: probe draining=%v shutting down=%v, locked %v %v", step, draining, shuttingDown, lockedDraining, lockedShutdown)
		}
	}
	if ready, message := d.apiState(); !ready {
		t.Fatalf("API not reported ready after start: %s", message)
	}
	check("started", func(s LocalStatus) bool { return s.Running && s.Runner == LocalRunnerStarting })

	if err := d.setLocalActivity(LocalActivity{Runs: 2, QueuedTriggers: 1, HeldLeases: 3}); err != nil {
		t.Fatal(err)
	}
	check("activity", func(s LocalStatus) bool {
		return s.Activity == LocalActivity{Runs: 2, QueuedTriggers: 1, HeldLeases: 3}
	})

	d.dashboardConnection(1)
	check("dashboard connection", func(s LocalStatus) bool { return s.Activity.DashboardConnections == 1 })
	d.dashboardConnection(-1)
	check("dashboard disconnection", func(s LocalStatus) bool { return s.Activity.DashboardConnections == 0 })

	d.reportLocalRunner(errors.New("runner binary missing"))
	check("runner unavailable", func(s LocalStatus) bool { return s.Runner == LocalRunnerUnavailable && s.RunnerError != nil })
	d.reportLocalRunner(nil)
	check("runner running", func(s LocalStatus) bool { return s.Runner == LocalRunnerRunning && s.RunnerError == nil })

	d.markDraining()
	check("draining", func(s LocalStatus) bool { return !s.Running && s.Stopping })
	d.mu.Lock()
	d.idleMu.Lock()
	d.idleRetiring = true
	d.idleMu.Unlock()
	d.mu.Unlock()
	if !d.resumePrivateIdle() {
		t.Fatal("idle retirement did not resume")
	}
	check("resumed", func(s LocalStatus) bool { return s.Running && !s.Stopping })

	session := r.run
	d.shutdownWithReason("test")
	check("shutting down", func(s LocalStatus) bool { return !s.Running && s.Stopping })
	<-session.done
	if ready, _ := d.apiState(); ready {
		t.Fatal("API still reported ready after the controller stopped")
	}
}

func TestControllerStatusReadsAWholeSnapshotDuringConcurrentChanges(t *testing.T) {
	f := &runtimeControllerFixture{}
	r := newRuntimeFixture(t, f)
	if _, err := NewLocalLifecycle(r, nil).EnsureStarted(t.Context(), LocalStartOptions{Home: f.home, Version: "v1"}); err != nil {
		t.Fatal(err)
	}
	d := r.run.daemon
	ctx, cancel := context.WithCancel(t.Context())
	var writers sync.WaitGroup
	writers.Go(func() {
		for n := 0; ctx.Err() == nil; n++ {
			if err := d.setLocalActivity(LocalActivity{Runs: n % 7, HeldLeases: n % 7}); err != nil {
				t.Error(err)
				return
			}
		}
	})
	writers.Go(func() {
		for ctx.Err() == nil {
			d.dashboardConnection(1)
			d.dashboardConnection(-1)
		}
	})
	writers.Go(func() {
		for n := 0; ctx.Err() == nil; n++ {
			if n%2 == 0 {
				d.reportLocalRunner(nil)
			} else {
				d.reportLocalRunner(errors.New("runner binary missing"))
			}
		}
	})
	for range 2000 {
		status := d.localControl()
		if status.Activity.Runs != status.Activity.HeldLeases {
			t.Errorf("status mixed two activity reports: %+v", status.Activity)
		}
		if (status.Runner == LocalRunnerUnavailable) != (status.RunnerError != nil) {
			t.Errorf("status mixed two runner reports: runner=%s error=%v", status.Runner, status.RunnerError)
		}
		if _, err := r.Status(t.Context()); err != nil {
			t.Error(err)
		}
	}
	cancel()
	writers.Wait()
}
