package wingd

import (
	"context"
	"fmt"

	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// LocalActivity counts live state, not historical runs or configured schedules.
type LocalActivity struct {
	Runs, QueuedTriggers, HeldLeases, DashboardConnections int
	// Unknown means the latest read failed, so the counts are from an earlier one.
	Unknown bool
}

// CurrentLocalSubject identifies the controller process from its OS account.
func CurrentLocalSubject() (string, error) {
	owner, err := controllerPeerIdentity()
	if err != nil {
		return "", err
	}
	return LocalSubject(owner, owner)
}

// LocalSubject checks the peer against the controller's OS account before minting local authority.
func LocalSubject(peer, owner localhostwire.LocalPeerIdentity) (string, error) {
	if peer.GOOS != owner.GOOS {
		return "", fmt.Errorf("wingd: peer platform does not match controller platform")
	}
	switch peer.GOOS {
	case "linux", "darwin":
		if peer.UID == nil || owner.UID == nil || *peer.UID != *owner.UID {
			return "", fmt.Errorf("wingd: local access requires the controller account's kernel UID")
		}
		return fmt.Sprintf("local:%d", *peer.UID), nil
	case "windows":
		if peer.SID == "" || owner.SID == "" || peer.SID != owner.SID {
			return "", fmt.Errorf("wingd: local access requires the controller account's client SID")
		}
		return "local:" + peer.SID, nil
	default:
		return "", fmt.Errorf("wingd: unsupported local platform %q", peer.GOOS)
	}
}

// LocalStartOptions carries spawn plumbing in arguments rather than environment variables.
type LocalStartOptions struct {
	Home, Executable, Version string
	Standalone                bool
}

// LocalRuntime uses the same internal/controller implementation, route policy and state owner.
type LocalRuntime interface {
	Run(context.Context, LocalStartOptions) error
	// AwaitReady waits for the next active Run's API, store and startup reconciliation.
	// A completed previous Run cannot satisfy a new readiness request.
	AwaitReady(context.Context) (LocalStatus, error)
	Status(context.Context) (LocalStatus, error)
	// Drain returns after the admission drain and controller shutdown complete.
	Drain(context.Context) error
}

// LocalStatus exposes version skew and activity without opening a second writing store handle.
type LocalStatus struct {
	Running, Installed bool
	PID                int
	Version            string
	Activity           LocalActivity
	// DashboardURL is the serving dashboard's origin, empty while it is not serving.
	DashboardURL string
	// DashboardError says why a running controller serves no dashboard.
	DashboardError string
	// Stopping marks a live controller that is draining toward exit.
	Stopping bool
	// Runner is LocalRunnerStarting until the controller's first runner check, then LocalRunnerRunning or
	// LocalRunnerUnavailable.
	Runner string
	// RunnerError says why no local runner can take jobs while Runner is LocalRunnerUnavailable.
	RunnerError *apierr.Error
}

// Local runner states reported in LocalStatus.Runner.
const (
	LocalRunnerStarting    = "starting"
	LocalRunnerRunning     = "running"
	LocalRunnerUnavailable = "unavailable"
)

// LocalReports receives what controller workers publish into the controller's status.
type LocalReports struct {
	// Activity replaces the live activity counts.
	Activity func(LocalActivity) error
	// Runner records each local runner check: nil while a runner can take jobs, otherwise why none can.
	Runner  func(error)
	Journal func(string, map[string]any)
	// HoldsRun reports whether a job of the run is admitted, waiting or still has a live process.
	HoldsRun func(string) bool
	// LaunchRunner serializes process startup with forced shutdown.
	LaunchRunner func(func(func(localhostwire.LocalRunnerInstance)) error) error
}

// ManagedUnitKind gives schedules and the controller one upgrade path.
type ManagedUnitKind string

const (
	ManagedController ManagedUnitKind = "controller"
	ManagedSchedule   ManagedUnitKind = "schedule"
)

// ManagedUnit records rendered argv for doctor to detect removed verbs as well as stale versions.
type ManagedUnit struct {
	Kind       ManagedUnitKind
	Name       string
	Executable string
	Version    string
	Arguments  []string
	Home       string
}

// ManagedUnitManager is shared by update, controller installation and schedule installation.
type ManagedUnitManager interface {
	ControllerInstalled(context.Context) (bool, error)
	InstallController(context.Context, LocalStartOptions) error
	UninstallController(context.Context) error
	// Refresh points installed units at the Executable and Version of the options. The manager's own home selects the units.
	Refresh(context.Context, LocalStartOptions) error
	Inspect(context.Context) ([]ManagedUnit, error)
}

// LocalLifecycle starts on demand and shares the runtime used by the daemon and dashboard commands.
type LocalLifecycle interface {
	EnsureStarted(context.Context, LocalStartOptions) (LocalStatus, error)
	InstallController(context.Context, LocalStartOptions) (LocalStatus, error)
	Stop(context.Context) error
	Status(context.Context) (LocalStatus, error)
	Doctor(context.Context, string) ([]localhostwire.LocalDoctorFinding, error)
}

// NewLocalLifecycle keeps service management outside controller request handling.
func NewLocalLifecycle(runtime LocalRuntime, units ManagedUnitManager) LocalLifecycle {
	return &localLifecycle{runtime: runtime, units: units, gate: make(chan struct{}, 1)}
}
