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
	state    CapacityStore
	compute  *LocalAdmission
	required bool
	Queued   func(context.Context, runspec.NodeRef, runstate.AcquireSlotResponse) error
}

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

// safety: leave runs once the job stops waiting on this machine, when the store queues it behind concurrency
// capacity or as the machine admits it, so a claim slot never waits on another run's concurrency group.
func (g StartGate) claimedNode(ctx context.Context, input NodeInput, leave func(), body func(context.Context) error) error {
	if g.state == nil {
		return errors.New("execution requires the store start boundary")
	}
	if g.required && g.compute == nil {
		return errors.New("local execution requires machine admission")
	}
	binding := runstate.CapacityBinding{RunID: input.Accepted.RunID, NodeID: input.NodeID, Generation: int64(input.Generation)}
	if leave == nil {
		leave = func() {}
	}
	granted, err := awaitStart(ctx, g.state, binding, executorActor(input), func(response runstate.AcquireSlotResponse) error {
		leave()
		if g.Queued == nil {
			return nil
		}
		return g.Queued(ctx, runspec.NodeRef{RunID: runspec.RunID(binding.RunID), NodeID: runspec.NodeID(binding.NodeID)}, response)
	})
	if err != nil || !granted {
		return err
	}
	admitted := func(ctx context.Context) error {
		leave()
		return body(ctx)
	}
	if g.compute == nil {
		return admitted(ctx)
	}
	row := runstate.NodeRow{Ref: runspec.NodeRef{RunID: runspec.RunID(input.Accepted.RunID), NodeID: runspec.NodeID(input.NodeID)}, Generation: input.Generation, Execution: input.Execution}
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

	if err := g.state.RelinquishStart(ctx, binding, executorActor(input)); err != nil {
		return err
	}
	return nil
}
