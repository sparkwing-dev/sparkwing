package wingd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/paths"
	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
	"github.com/sparkwing-dev/sparkwing/internal/sessionledger"
)

func (d *Daemon) launchLocalRunner(start func(func(localhostwire.LocalRunnerInstance)) error) error {
	d.runnerChanges.lock()
	defer d.runnerChanges.unlock()
	if d.isDraining() || d.controlState().shuttingDown {
		return errControllerStopping
	}
	return start(func(instance localhostwire.LocalRunnerInstance) {
		d.launchedRunners = append(d.launchedRunners, instance)
	})
}

func (d *Daemon) finishGracefulDrain(reason string) {
	d.runnerChanges.lock()
	defer d.runnerChanges.unlock()
	if !d.forceInProgress.Load() && !d.controlState().shuttingDown {
		d.shutdownWithReason(reason)
	}
}

func (d *Daemon) forceLocalRunnerShutdown(ctx context.Context, subject string) (remaining int, result error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	wasDraining := d.isDraining()
	defer func() {
		if result != nil && !wasDraining {
			d.mu.Lock()
			d.draining = false
			d.publishControlLocked()
			d.mu.Unlock()
		}
	}()
	remaining, err := d.beginDrain()
	if err != nil {
		return remaining, err
	}
	registry, ok := d.cfg.Runs.(interface {
		LocalRunnerProcesses(context.Context, string) ([]localhostwire.LocalRunnerInstance, error)
		SettleJoinedLocalRunner(context.Context, string, string) error
	})
	if !ok {
		return remaining, errors.New("local runner process inventory is unavailable")
	}
	instances, err := registry.LocalRunnerProcesses(ctx, subject)
	if err != nil {
		return remaining, err
	}
	owned := append(slices.Clone(instances), d.launchedRunners...)
	if err := WaitLocalRunnerShutdown(ctx, d.runnerHost, true); err != nil {
		return remaining, err
	}
	for _, instance := range owned {
		if err := d.killLocalRunner(ctx, instance); err != nil {
			return remaining, err
		}
		if err := RemoveLocalRunnerStartupEnvironment(d.layout.home, instance.ID); err != nil {
			return remaining, err
		}
	}
	if err := waitForRunnerJobs(ctx, d.cleanupAdmissionProcesses); err != nil {
		return remaining, err
	}
	ledger := sessionledger.Open(paths.PathsAt(d.layout.home).SessionLedgerDir())
	outcomes, err := ledger.Sweep(ctx, sessionledger.SweepOptions{StoppedOwner: func(pid int, birth string) bool {
		return pid > 1 && birth != "" && slices.ContainsFunc(owned, func(instance localhostwire.LocalRunnerInstance) bool {
			return instance.PID == pid && instance.ProcessBirth == birth
		})
	}})
	for _, outcome := range outcomes {
		err = errors.Join(err, outcome.Err)
	}
	if err != nil {
		return remaining, err
	}
	for _, instance := range instances {
		if err := registry.SettleJoinedLocalRunner(ctx, subject, instance.ID); err != nil {
			return remaining, err
		}
	}
	return remaining, nil
}

func (d *Daemon) killLocalRunner(ctx context.Context, instance localhostwire.LocalRunnerInstance) (result error) {
	host := d.runnerHost
	if instance.PID != 0 && host.GOOS != "windows" {
		alive, err := LocalRunnerProcessAlive(instance)
		if err != nil {
			return err
		}
		if !alive {
			return RemoveLocalRunnerService(ctx, host, instance.ID)
		}
	}
	switch host.GOOS {
	case "darwin":
		name := LocalRunnerServiceName(host.SparkwingHome, instance.ID)
		for _, domain := range []string{"gui", "user"} {
			target := fmt.Sprintf("%s/%d/%s", domain, host.UID, name)
			if err := runnerManagerCommand(ctx, host, "launchctl", "kill", "SIGKILL", target); err != nil && !strings.Contains(runnerManagerMessage(err), "no such process") {
				if runnerManagerMissing(err) {
					continue
				}
				return err
			}
			if err := runnerManagerCommand(ctx, host, "launchctl", "bootout", target); err != nil && !runnerManagerMissing(err) {
				return err
			}
			break
		}
	case "windows":
		process, err := os.FindProcess(instance.PID)
		if err != nil {
			if errors.Is(admissionProcessRunning(instance.PID), procgroup.ErrProcessAbsent) {
				return nil
			}
			return err
		}
		defer func() { result = errors.Join(result, process.Release()) }()
		alive, err := LocalRunnerProcessAlive(instance)
		if err != nil || !alive {
			return err
		}
		if err := process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			return err
		}
	default:
		if instance.PID == 0 {
			return nil
		}
		return killAdmissionExecution(instance.PID, instance.ProcessBirth)
	}
	if instance.PID == 0 {
		return nil
	}
	for {
		alive, err := LocalRunnerProcessAlive(instance)
		if err != nil || !alive {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

var errRunnerJobClosing = errors.New("waiting for the runner's Job Object to close")

func waitForRunnerJobs(ctx context.Context, cleanup func(context.Context) error) error {
	for {
		err := cleanup(ctx)
		if !errors.Is(err, errRunnerJobClosing) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}
