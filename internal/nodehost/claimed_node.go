package nodehost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/lease"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/secrets"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// ClaimStore supplies persisted acceptance and renewal under the awarded identity.
// RenewNodeClaim also keeps the claim's continuously live concurrency holders live.
type ClaimStore interface {
	NodeTransitionStore
	RenewNodeClaim(context.Context, runspec.NodeRef, runstate.Actor) (runstate.LeaseBeat, error)
}

// ClaimedNodeHost owns source and lease lifetime for an awarded remote job.
// Source contains the captured process base and live source authority;
// it must be built by the placement before entry acquisition starts.
type ClaimedNodeHost struct {
	Snapshots CapturedEnvironmentLoader
	Store     ClaimStore
	Lease     lease.Keeper
	Source    source.Options
	Acquire   func(context.Context, source.Spec, source.Options) (*source.Entry, error)
	Executor  NodeHost
	Masker    *secrets.Masker
	Masks     *MaskRegistry
	Admission StartGate
}

// Execute accepts only store-derived inputs, without a pre-acquired entry.
// A successful first renewal precedes every source, install and SDK operation.
func (h *ClaimedNodeHost) Execute(parent context.Context, input NodeInput) (err error) {
	if h.Store == nil || h.Executor == nil || h.Masker == nil {
		return errors.New("claimed node host requires store, executor and masking adapters")
	}
	defer func() { err = maskHostError(err, h.Masker) }()
	if input.Entry != nil || input.Accepted.RunID == "" || input.NodeID == "" || input.Authority.CapabilityPrefix == "" || input.Authority.Holder == "" || input.Generation < 1 || input.Attempt < 0 {
		return fmt.Errorf("claimed node host requires an unacquired, accepted award: run %q, job %q, holder %q, generation %d, attempt %d, credential %t, source acquired %t",
			input.Accepted.RunID, input.NodeID, input.Authority.Holder, input.Generation, input.Attempt, input.Authority.CapabilityPrefix != "", input.Entry != nil)
	}
	if h.Lease.Interval <= 0 || h.Lease.Lease <= h.Lease.Interval {
		return errors.New("claimed node host requires a positive renewal interval below its lease")
	}
	if err := h.Masks.initializeSeal(input.Accepted); err != nil {
		return err
	}
	if err := context.Cause(parent); err != nil {
		return err
	}
	spec, snapshot, err := h.sourceSpec(parent, &input)
	if err != nil {
		return err
	}
	// perf: sourceSpec just read this run's snapshot; reuse it rather than reading twice back to back.
	if err := h.Masks.initializeAcceptedSnapshot(snapshot, input.Accepted); err != nil {
		return err
	}
	actor := executorActor(input)
	ref := runspec.NodeRef{RunID: runspec.RunID(input.Accepted.RunID), NodeID: runspec.NodeID(input.NodeID)}
	ctx, stop := keepNode(parent, h.Lease, h.Store, ref, actor)
	defer stop()
	if err := context.Cause(ctx); err != nil {
		return h.setupFailure(ctx, input, err)
	}
	entered := false
	err = h.Admission.executeClaim(ctx, input, nil, h.Executor, func(ctx context.Context, execute func(context.Context, NodeInput) error) error {
		entered = true
		return h.execute(ctx, input, spec, snapshot.Run.Lineage, execute)
	})
	if err != nil && !entered {
		return h.setupFailure(ctx, input, err)
	}
	return err
}

func (h *ClaimedNodeHost) execute(ctx context.Context, input NodeInput, spec source.Spec, lineage runspec.Lineage, execute func(context.Context, NodeInput) error) (err error) {
	acquire := h.Acquire
	if acquire == nil {
		acquire = source.Acquire
	}
	var accepted runspec.Spec
	if err := json.Unmarshal(input.Accepted.Spec, &accepted); err != nil {
		return h.setupFailure(ctx, input, err)
	}
	options := h.Source
	options.Run, options.Lineage = input.Accepted.RunID, lineage
	observe := options.Timing
	options.Timing = func(ctx context.Context, timing source.Timing) {
		if observe != nil {
			observe(ctx, timing)
		}
		input.Preparation = append(input.Preparation, timing)
	}
	options.Base, err = capturedBase(ctx, options.Base, h.Snapshots, accepted.Request.Request.Env)
	if err != nil {
		return h.setupFailure(ctx, input, err)
	}
	entry, err := acquire(ctx, spec, options)
	if entry != nil {
		defer func() {
			if closeErr := entry.Close(); closeErr != nil {
				err = errors.Join(err, closeErr)
			}
		}()
	}
	if cause := context.Cause(ctx); cause != nil {
		return h.setupFailure(ctx, input, cause)
	}
	if err == nil {
		switch {
		case entry == nil:
			err = errors.New("source acquisition returned no entry")
		case entry.Engine.Identity != *spec.Engine:
			err = executorError(hosterr.SpecDrift, "source engine differs from the accepted release")
		case spec.SHA != "" && !strings.EqualFold(entry.SHA, spec.SHA):
			err = executorError(hosterr.SpecDrift, "source commit differs from the accepted commit")
		case entry.RepoKey != spec.RepoKey:
			err = executorError(hosterr.SpecDrift, "source repository differs from the accepted repository")
		}
	}
	if err != nil {
		return h.setupFailure(ctx, input, err)
	}
	input.Entry, input.Engine = entry, entry.Engine
	err = execute(ctx, input)
	return errors.Join(err, context.Cause(ctx))
}

func (h *ClaimedNodeHost) sourceSpec(ctx context.Context, input *NodeInput) (source.Spec, store.RunSnapshot, error) {
	snapshot, err := h.Store.ReadSnapshot(ctx, input.Accepted.RunID)
	if err != nil {
		return source.Spec{}, store.RunSnapshot{}, err
	}
	accepted, err := ownerAccepted(snapshot.Run)
	if err != nil {
		return source.Spec{}, store.RunSnapshot{}, err
	}
	accepted.JobSeal = input.Accepted.JobSeal
	if !reflect.DeepEqual(accepted, input.Accepted) {
		return source.Spec{}, store.RunSnapshot{}, executorError(hosterr.SpecDrift, "job award differs from persisted acceptance")
	}
	if input.Engine.Identity != snapshot.Run.Spec.Resolved.Engine {
		return source.Spec{}, store.RunSnapshot{}, executorError(hosterr.SpecDrift, "job award differs from the accepted engine")
	}
	ref := runspec.NodeRef{RunID: runspec.RunID(input.Accepted.RunID), NodeID: runspec.NodeID(input.NodeID)}
	row, err := h.Store.ReadNode(ctx, ref)
	if err != nil {
		return source.Spec{}, store.RunSnapshot{}, err
	}
	if row.Ref != ref || row.ClaimedBy != input.Authority.Holder || row.CapabilityPrefix != input.Authority.CapabilityPrefix || row.Generation != input.Generation || row.Attempt != input.Attempt {
		return source.Spec{}, store.RunSnapshot{}, executorError(hosterr.LockHeld, "job award no longer holds the persisted claim")
	}
	constructed, err := NewNodeInput(accepted, row, input.Engine, input.GrantedRunner)
	if err != nil {
		return source.Spec{}, store.RunSnapshot{}, err
	}
	if constructed.SpecHash != input.SpecHash || !reflect.DeepEqual(constructed.Execution, input.Execution) {
		return source.Spec{}, store.RunSnapshot{}, executorError(hosterr.SpecDrift, "job award differs from persisted execution settings")
	}
	input.earlyProbes = constructed.earlyProbes
	spec, err := source.ForExecution(*snapshot.Run.Spec)
	return spec, snapshot, err
}

func (h *ClaimedNodeHost) setupFailure(ctx context.Context, input NodeInput, failure error) error {
	return claimSetupFailure(ctx, input, failure, h.Masker.Mask, h.Store.TransitionNode, h.Store.ReadSnapshot)
}

func claimSetupFailure(ctx context.Context, input NodeInput, failure error, mask func(string) string, transition func(context.Context, store.NodeCommand) (runstate.Applied, error), readSnapshot func(context.Context, string) (store.RunSnapshot, error)) error {
	var decision *admissionFailure
	if errors.As(failure, &decision) && decision.committed {
		if decision.Outcome == runstate.NodeSkipped {
			return nil
		}
		return failure
	}

	return reportClaimSetup(ctx, input, failure, persistedNodeCancellation(ctx, readSnapshot, input, failure), mask, transition)
}

func reportClaimSetup(ctx context.Context, input NodeInput, failure error, persisted *lease.CancelError, mask func(string) string, transition func(context.Context, store.NodeCommand) (runstate.Applied, error)) error {
	original := failure
	if persisted != nil {
		failure = persisted
	}
	// safety: a claim whose run's cancellation persisted is reported cancelled even when its host is ending, since
	// no other holder can settle it before its lease lapses; other host endings leave the claim to lapse and requeue.
	if cause := context.Cause(ctx); cause != nil && persisted == nil {
		var cancelled *lease.CancelError
		if !errors.As(cause, &cancelled) {
			return errors.Join(failure, cause)
		}
		failure = cause
	}
	code := hosterr.Internal
	var structured *apierr.Error
	if errors.As(failure, &structured) {
		code = structured.Code
	}
	result := runstate.NodeResult{Outcome: runstate.NodeFailed, Reason: string(code), MaskedError: boundedNodeErrText(mask(failure.Error()))}
	var refused *admissionFailure
	if errors.As(failure, &refused) && waitFailure(failure, refused) == nil {
		result.Outcome, result.Reason = refused.Outcome, refused.Reason
	}
	var cancelled *lease.CancelError
	if errors.As(failure, &cancelled) || ctx.Err() != nil {
		result.Outcome, result.Reason = runstate.NodeCancelled, string(hosterr.ReasonCancelled)
	}
	result = recordNodeFailure(input.NodeID, result, mask)
	reportCtx := lease.ExecutionContext(ctx)
	_, err := transition(reportCtx, store.ReportNode{Ref: runspec.NodeRef{RunID: runspec.RunID(input.Accepted.RunID), NodeID: runspec.NodeID(input.NodeID)}, Actor: executorActor(input), SourceAttempt: &input.Attempt, Result: &result, Outcome: result.Outcome})
	if refused != nil && waitFailure(failure, refused) == nil && ctx.Err() == nil {
		if result.Outcome == runstate.NodeSkipped {
			return err
		}
		return errors.Join(failure, err)
	}
	if cancelled != nil {
		return errors.Join(cancelled, independentFailure(original), err)
	}
	return errors.Join(context.Cause(ctx), &apierr.Error{Code: code, Message: result.MaskedError}, err)
}

func startHostKeeper(parent context.Context, keeper lease.Keeper) (context.Context, func()) {
	ready := make(chan struct{})
	var once sync.Once
	observe := keeper.Observe
	keeper.Observe = func(beat lease.Beat) {
		if observe != nil {
			observe(beat)
		}
		once.Do(func() { close(ready) })
	}
	ctx, stop := keeper.Run(parent)
	select {
	case <-ctx.Done():
	case <-ready:
	}
	return ctx, stop
}

func keepNode(parent context.Context, keeper lease.Keeper, state interface {
	RenewNodeClaim(context.Context, runspec.NodeRef, runstate.Actor) (runstate.LeaseBeat, error)
	ReadNode(context.Context, runspec.NodeRef) (runstate.NodeRow, error)
}, ref runspec.NodeRef, actor runstate.Actor,
) (context.Context, func()) {
	keeper.Identity = lease.Identity{Role: "NODE", Unit: "node", Run: string(ref.RunID), Node: string(ref.NodeID), Generation: int64(actor.Generation)}
	keeper.Renew = func(ctx context.Context) (lease.Beat, error) {
		beat, err := state.RenewNodeClaim(ctx, ref, actor)
		return lease.Beat{ExpiresAt: beat.ExpiresAt, CancelRequested: beat.CancelRequested, CancelReason: beat.CancelReason, Watched: beat.Watched, WatchedNodes: beat.WatchedNodes}, err
	}
	keeper.WaitCancellation = func(ctx context.Context) *lease.CancelError {
		return waitClaimCancellation(ctx, state.ReadNode, ref, actor)
	}
	return startHostKeeper(parent, keeper)
}

var (
	_ NodeHost   = (*ClaimedNodeHost)(nil)
	_ ClaimStore = (*store.Tenant)(nil)
)
