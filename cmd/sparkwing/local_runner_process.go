package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/crontimer"
	"github.com/sparkwing-dev/sparkwing/internal/engine"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	wingdclient "github.com/sparkwing-dev/sparkwing/internal/wingd/client"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

const (
	localRunnerCheckInterval = time.Second
	localRunnerMaxRetry      = time.Minute
)

var (
	startLocalRunnerProcess = wingd.StartLocalRunnerProcess
	waitLocalRunnerShutdown = wingd.WaitLocalRunnerShutdown
)

type localRunnerDiscovery interface {
	Active(context.Context) (localhostwire.LocalRunnerInstance, error)
	Read(context.Context, string) (localhostwire.LocalRunnerInstance, error)
}

type localRunnerProcessSupervisor struct {
	registry     localRunnerDiscovery
	version      string
	build        string
	start        func(context.Context, string, wingd.RunnerLimits) error
	alive        func(localhostwire.LocalRunnerInstance) (bool, error)
	report       func(error)
	observations chan string
	liveID       string
	limits       func(context.Context) (wingd.RunnerLimits, error)
	applied      func(localhostwire.LocalRunnerInstance) (wingd.RunnerLimits, bool)
	// safety: runners this supervisor started keep whatever limits the service manager granted,
	// so a refused limit cannot restart them on every check.
	started map[string]bool
}

func superviseLocalRunnerProcess(ctx context.Context, host crontimer.Host, reports wingd.LocalReports, monitor *pendingRunnerMonitor, pending func(context.Context, time.Time) (map[string]time.Time, error)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if reports.LaunchRunner == nil {
		return errors.New("local runner supervisor requires a launch guard")
	}
	executable, build, err := engine.RetainExecutable(filepath.Join(host.SparkwingHome, "runners", "builds"), host.Binary, "")
	if err != nil {
		return err
	}
	host.Binary = executable
	host.Env = make(map[string]string)
	for _, assignment := range os.Environ() {
		name, value, ok := strings.Cut(assignment, "=")
		if ok && name != "" {
			host.Env[name] = value
		}
	}
	registry, err := wingdclient.NewLocalRunnerClient(host.SparkwingHome, host.Version)
	if err != nil {
		return err
	}
	var observations chan string
	if monitor != nil {
		observations = make(chan string, 1)
		observeCtx, stop := context.WithCancel(ctx)
		observed := make(chan struct{})
		go func() {
			defer close(observed)
			monitor.sample(observeCtx, host.SparkwingHome, pending, reports.Journal, observations)
		}()
		defer func() { stop(); <-observed }()
	}
	supervisor := localRunnerProcessSupervisor{
		observations: observations, registry: registry, version: host.Version, build: build, alive: wingd.LocalRunnerProcessAlive, report: reports.Runner,
		start: func(ctx context.Context, id string, limits wingd.RunnerLimits) error {
			return reports.LaunchRunner(func(record func(localhostwire.LocalRunnerInstance)) error {
				return startLocalRunnerProcess(ctx, host, id, limits, record)
			})
		},
		limits: localRunnerLimits(), started: make(map[string]bool),
		applied: func(instance localhostwire.LocalRunnerInstance) (wingd.RunnerLimits, bool) {
			return wingd.LocalRunnerAppliedLimits(instance.PID)
		},
	}
	return supervisor.run(ctx)
}

func (s localRunnerProcessSupervisor) run(ctx context.Context) error {
	delay := localRunnerCheckInterval
	for {
		// safety: runs hosted by the CLI need no runner, so a runner that cannot start must not stop
		// the controller; queued jobs wait and the controller log names the cause.
		serving, err := s.ensure(ctx)
		if ctx.Err() == nil {
			if serving {
				s.report(nil)
			} else {
				s.report(err)
			}
		}
		s.observeRunner(s.liveID)
		if err != nil && ctx.Err() == nil {
			message := "local runner unavailable; queued jobs wait until it starts"
			if serving {
				message = "could not replace the local runner; the previous runner keeps running jobs"
			}
			slog.Error(message, "err", err, "retry_in", delay)
			delay = min(2*delay, localRunnerMaxRetry)
		} else {
			delay = localRunnerCheckInterval
		}
		select {
		case <-ctx.Done():
			// safety: controller replacement must leave runner-owned hosts and services alive.
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}

func (s *localRunnerProcessSupervisor) observeRunner(id string) {
	if s.observations == nil {
		return
	}
	select {
	case <-s.observations:
	default:
	}
	s.observations <- id
}

// safety: serving counts an outdated runner still active while its successor fails to start; its jobs still run.
func (s *localRunnerProcessSupervisor) ensure(ctx context.Context) (serving bool, err error) {
	s.liveID = ""
	if err := ctx.Err(); err != nil {
		return false, err
	}
	instance, err := s.registry.Active(ctx)
	if err == nil {
		alive, err := s.alive(instance)
		if err != nil {
			return false, fmt.Errorf("inspect local runner %s: %w", instance.ID, err)
		}
		if alive {
			s.liveID = instance.ID
		}
		if alive && instance.Version == s.version && instance.BuildIdentity == s.build && s.limitsCurrent(ctx, instance) {
			return true, nil
		}
		serving = alive
	} else if !localRunnerNotFound(err) {
		return false, err
	}
	if !serving {
		s.observeRunner("")
	}
	var limits wingd.RunnerLimits
	if s.limits != nil {
		if limits, err = s.limits(ctx); err != nil {
			return serving, err
		}
	}
	id := rand.Text()
	if s.started != nil {
		s.started[id] = true
	}
	ctx, cancel := context.WithTimeout(ctx, wingdclient.RequestTimeout)
	defer cancel()
	if err := s.start(ctx, id, limits); err != nil {
		return serving, err
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		instance, err := s.registry.Read(ctx, id)
		if err == nil {
			if instance.Version != s.version || instance.BuildIdentity != s.build {
				return serving, errors.New("local runner started with a different version or executable")
			}
			alive, err := s.alive(instance)
			if err != nil {
				return serving, err
			}
			if !alive || instance.State == runstate.LocalRunnerStopped || instance.State == runstate.LocalRunnerDraining {
				return serving, errors.New("local runner stopped before activation")
			}
			if instance.State == runstate.LocalRunnerActive {
				s.liveID = instance.ID
				return true, nil
			}
		} else if !localRunnerNotFound(err) {
			return serving, err
		}
		select {
		case <-ctx.Done():
			return serving, fmt.Errorf("local runner %s did not activate: %w", id, ctx.Err())
		case <-ticker.C:
		}
	}
}

// safety: a runner a previous controller started under another budget is replaced, so a changed
// admission.budget applies after the controller restarts.
func (s localRunnerProcessSupervisor) limitsCurrent(ctx context.Context, instance localhostwire.LocalRunnerInstance) bool {
	if s.applied == nil || s.started[instance.ID] {
		return true
	}
	applied, ok := s.applied(instance)
	if !ok {
		return true
	}
	limits, err := s.limits(ctx)
	return err == nil && applied.Matches(limits)
}

func localRunnerNotFound(err error) bool {
	var failure *apierr.Error
	return errors.As(err, &failure) && failure.Code == apierr.NotFound
}

func localRunnerLimits() func(context.Context) (wingd.RunnerLimits, error) {
	var known *wingd.RunnerLimits
	return func(ctx context.Context) (wingd.RunnerLimits, error) {
		if known != nil {
			return *known, nil
		}
		budget, err := wingd.ResolveBudget("")
		if err != nil {
			return wingd.RunnerLimits{}, err
		}
		limits, err := wingd.LocalRunnerLimits(ctx, budget.Budget)
		if err != nil {
			return wingd.RunnerLimits{}, err
		}
		known = &limits
		return limits, nil
	}
}
