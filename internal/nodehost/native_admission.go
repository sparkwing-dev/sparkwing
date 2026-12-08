package nodehost

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

// StartGate asks the store for permission before acquiring optional host compute.
type StartGate struct {
	state        CapacityStore
	compute      *LocalAdmission
	required     bool
	memoSessions chan struct{}
	Queued       func(context.Context, runspec.NodeRef, runstate.AcquireSlotResponse) error
}

// perf: each award constructs its own host, so pre-admission SDK sessions share one process-wide slot.
var processMemoSessions = make(chan struct{}, 1)

func ComposeStartGate(state CapacityStore, compute *LocalAdmission, required bool) StartGate {
	return StartGate{state: state, compute: compute, required: required, memoSessions: processMemoSessions}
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

func (g StartGate) claimPermit(ctx context.Context, input NodeInput, leave func()) (bool, error) {
	if g.state == nil {
		return false, errors.New("execution requires the store start boundary")
	}
	if g.required && g.compute == nil {
		return false, errors.New("local execution requires machine admission")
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
	native, ok := host.(*nodeExecutor)
	if !ok || g.compute == nil || !input.memoBeforeAdmission {
		return g.claimedNode(ctx, input, leave, func(ctx context.Context) error { return execute(ctx, host.Execute) })
	}
	granted, err := g.claimPermit(ctx, input, leave)
	if err != nil || !granted {
		return err
	}
	admission := &memoAdmission{sessions: g.memoSessions, acquire: func(ctx context.Context, body func(context.Context) error) error {
		return g.compute.node(ctx, input.Accepted, admissionRow(input), func(ctx context.Context) error {
			if leave != nil {
				leave()
			}
			return body(ctx)
		})
	}}
	return execute(ctx, func(ctx context.Context, current NodeInput) error {
		return native.execute(ctx, current, admission)
	})
}

// safety: leave releases claim inventory when the job waits for a concurrency group or reaches machine capacity.
func (g StartGate) claimedNode(ctx context.Context, input NodeInput, leave func(), body func(context.Context) error) error {
	granted, err := g.claimPermit(ctx, input, leave)
	if err != nil || !granted {
		return err
	}
	admitted := func(ctx context.Context) error {
		if leave != nil {
			leave()
		}
		return body(ctx)
	}
	if g.compute == nil {
		return admitted(ctx)
	}
	row := admissionRow(input)
	var spec runspec.Spec
	if err := json.Unmarshal(input.Accepted.Spec, &spec); err != nil {
		return err
	}
	if spec.Request.Request.Burst == nil {
		return g.compute.node(ctx, input.Accepted, row, admitted)
	}
	err = g.compute.tryNode(ctx, input.Accepted, row, admitted)
	if !errors.Is(err, errComputeBusy) {
		return err
	}

	binding := runstate.CapacityBinding{RunID: input.Accepted.RunID, NodeID: input.NodeID, Generation: int64(input.Generation)}
	return g.state.RelinquishStart(ctx, binding, executorActor(input))
}

func admissionRow(input NodeInput) runstate.NodeRow {
	return runstate.NodeRow{
		Ref:        runspec.NodeRef{RunID: runspec.RunID(input.Accepted.RunID), NodeID: runspec.NodeID(input.NodeID)},
		Generation: input.Generation, Execution: input.Execution,
	}
}
