package runstate

// WaitCause names what holds a job that is not executing. It is the one vocabulary for waits: a job has at most one
// cause at a time, and its status_detail is that cause in words. A cause needs a recorded transition or current state
// that shows it; without one it is WaitUnknown, never the nearest other cause.
type WaitCause string

// The causes a wait can have, in the order a job meets them.
const (
	WaitDependencies     WaitCause = "dependencies"
	WaitRelease          WaitCause = "release"
	WaitApproval         WaitCause = "approval"
	WaitRunOwner         WaitCause = "run_owner"
	WaitScheduledStart   WaitCause = "scheduled_start"
	WaitPlacement        WaitCause = "placement"
	WaitConcurrencyGroup WaitCause = "concurrency_group"
	WaitRunLimit         WaitCause = "run_limit"
	WaitClaim            WaitCause = "claim"
	WaitStart            WaitCause = "start"
	WaitMachineCapacity  WaitCause = "machine_capacity"
	WaitRetryBackoff     WaitCause = "retry_backoff"
	WaitChildRun         WaitCause = "child_run"
	WaitPaused           WaitCause = "paused"
	WaitCancellation     WaitCause = "cancellation"
	WaitUnknown          WaitCause = "unknown"
)
