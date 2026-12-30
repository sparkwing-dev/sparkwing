package sparkwing

import "context"

// FailureStage identifies which lifecycle stage produced a node failure.
// It is carried on [Failure] so a failure-aware OnFailure recovery can
// distinguish "the action failed" from "the action succeeded but its
// Verify postcondition failed."
type FailureStage int

const (
	// StageAction marks a failure in the node's action: its Run exited
	// non-zero, panicked, or hit its Timeout.
	StageAction FailureStage = iota
	// StageVerify marks a failure in the node's Verify postcondition: the
	// action completed, but the check returned a non-nil error.
	StageVerify
)

// String returns "action" or "verify".
func (s FailureStage) String() string {
	if s == StageVerify {
		return "verify"
	}
	return "action"
}

// Failure describes why a node terminated unsuccessfully. It is passed
// to a failure-aware OnFailure recovery callback (a
// func(ctx, Failure) error) so recovery logic can branch on the stage at
// which the node failed.
//
// The two stages call for different recovery. An action failure may have
// left state half-applied -- converging forward (re-running the action)
// is usually safer than blindly rolling back. A verify failure means the
// action ran to completion, so the prior artifact is a clean rollback
// target. A check that can end "could not check" as well as "unhealthy" must
// say so in its message, because [Failure.Err] does not carry its error type.
type Failure struct {
	// Stage is the lifecycle stage that produced the failure.
	Stage FailureStage
	// Err is an *apierr.Error with the failure's code and secret-masked message.
	// The source job ran in another process, so errors.Is and errors.As never
	// match the error value or type its action or check returned.
	Err error
}

// VerifyFn is a postcondition checked after a node's action succeeds. A
// non-nil return fails the node at [StageVerify].
type VerifyFn func(ctx context.Context) error

// FailureRecoveryFn is the failure-aware recovery shape [JobNode.OnFailure]
// accepts in addition to a [Workable] or a func(ctx) error. It receives
// the [Failure] describing how the node terminated, so recovery can
// branch on f.Stage and inspect f.Err.
type FailureRecoveryFn func(ctx context.Context, f Failure) error

// VerifyError wraps an error with a "verify: " prefix and unwraps to it. The
// engine never returns one: a recovery reads the stage from [Failure.Stage].
type VerifyError struct{ Err error }

func (e *VerifyError) Error() string { return "verify: " + e.Err.Error() }
func (e *VerifyError) Unwrap() error { return e.Err }

type failureCtxKey struct{}

func withFailure(ctx context.Context, f Failure) context.Context {
	return context.WithValue(ctx, failureCtxKey{}, f)
}

func failureFromContext(ctx context.Context) Failure {
	if f, ok := ctx.Value(failureCtxKey{}).(Failure); ok {
		return f
	}
	return Failure{}
}

type recoveryFn struct {
	fn FailureRecoveryFn
}

func (c *recoveryFn) Work(w *Work) (*WorkStep, error) {
	Step(w, "run", func(ctx context.Context) error {
		return c.fn(ctx, failureFromContext(ctx))
	})
	return nil, nil
}
