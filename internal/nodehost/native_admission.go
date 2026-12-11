package nodehost

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

// StartGate asks the store for permission before acquiring optional host compute.
type StartGate struct {
	state    CapacityStore
	compute  *LocalAdmission
	required bool
	billing  func(context.Context, NodeInput) *capability.BillingProvenance
	Queued   func(context.Context, runspec.NodeRef, runstate.AcquireSlotResponse) error
}

// perf: each award constructs its own host, so pre-admission SDK sessions share one process-wide slot.
var processMemoActive atomic.Bool

func ComposeStartGate(state CapacityStore, compute *LocalAdmission, required bool) StartGate {
	return StartGate{state: state, compute: compute, required: required}
}

// perf: one run holds no more claims waiting for this machine than its grantable cores admit as one-core jobs,
// capped by the run's workers; zero leaves the claims unbounded.
func (g StartGate) claimWidth(ctx context.Context, workers int) int {
	cores, ok := g.compute.grantableCores(ctx)
	if !ok {
		return workers
	}
	width := max(1, int(cores))
	if workers > 0 {
		width = min(width, workers)
	}
	return width
}

func (g StartGate) claimPermit(ctx context.Context, input NodeInput, leave func()) (runstate.AcquireSlotResponse, error) {
	if g.state == nil {
		return runstate.AcquireSlotResponse{}, errors.New("execution requires the store start boundary")
	}
	if g.required && g.compute == nil {
		return runstate.AcquireSlotResponse{}, errors.New("local execution requires machine admission")
	}
	binding := runstate.CapacityBinding{RunID: input.Accepted.RunID, NodeID: input.NodeID, Generation: int64(input.Generation)}
	return awaitStart(ctx, g.state, binding, executorActor(input), func(response runstate.AcquireSlotResponse) error {
		if leave != nil {
			leave()
		}
		if g.Queued == nil {
			return nil
		}
		return g.Queued(ctx, runspec.NodeRef{RunID: runspec.RunID(binding.RunID), NodeID: runspec.NodeID(binding.NodeID)}, response)
	})
}

func (g StartGate) executeClaim(ctx context.Context, input NodeInput, leave func(), host NodeHost, execute func(context.Context, func(context.Context, NodeInput) error) error) error {
	var probe func(context.Context, acquireNode) error
	if native, ok := host.(*nodeExecutor); ok && input.memoBeforeAdmission && g.billing != nil {
		if billing := g.billing(ctx, input); billing != nil && !billing.Metered {
			probe = func(ctx context.Context, onMiss acquireNode) error {
				return execute(ctx, func(ctx context.Context, current NodeInput) error {
					return native.execute(ctx, current, onMiss)
				})
			}
		}
	}
	return g.admitClaim(ctx, input, leave, func(ctx context.Context) error { return execute(ctx, host.Execute) }, probe)
}

type acquireNode func(context.Context, func(context.Context) error) error

// safety: leave releases claim inventory when the job waits for a concurrency group or reaches machine capacity.
func (g StartGate) admitClaim(ctx context.Context, input NodeInput, leave func(), body func(context.Context) error, probe func(context.Context, acquireNode) error) error {
	permit, err := g.claimPermit(ctx, input, leave)
	if err != nil || permit.Kind == "" {
		return err
	}
	admitted := func(ctx context.Context, run func(context.Context) error) error {
		if leave != nil {
			leave()
		}
		return run(ctx)
	}
	if g.compute == nil {
		return admitted(ctx, body)
	}
	row := admissionRow(input)
	var spec runspec.Spec
	if err := json.Unmarshal(input.Accepted.Spec, &spec); err != nil {
		return err
	}
	blocking := func(ctx context.Context, run func(context.Context) error) error {
		return g.compute.machine(ctx, input.Accepted, row, permit, false, func(ctx context.Context) error { return admitted(ctx, run) })
	}
	burst := spec.Request.Request.Burst != nil
	if burst || probe != nil {
		err := g.compute.machine(ctx, input.Accepted, row, permit, true, func(ctx context.Context) error { return admitted(ctx, body) })
		if !errors.Is(err, errComputeBusy) {
			return err
		}
		if burst {
			binding := runstate.CapacityBinding{RunID: input.Accepted.RunID, NodeID: input.NodeID, Generation: int64(input.Generation)}
			return g.state.RelinquishStart(ctx, binding, executorActor(input))
		}
		if processMemoActive.CompareAndSwap(false, true) {
			release := sync.OnceFunc(func() { processMemoActive.Store(false) })
			defer release()
			return probe(ctx, func(ctx context.Context, run func(context.Context) error) error {
				release()
				return blocking(ctx, run)
			})
		}
	}
	return blocking(ctx, body)
}

func admissionRow(input NodeInput) runstate.NodeRow {
	return runstate.NodeRow{
		Ref:        runspec.NodeRef{RunID: runspec.RunID(input.Accepted.RunID), NodeID: runspec.NodeID(input.NodeID)},
		Generation: input.Generation, Execution: input.Execution,
	}
}
