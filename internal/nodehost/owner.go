package nodehost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"sync/atomic"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/builtcode"
	"github.com/sparkwing-dev/sparkwing/internal/lease"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/secrets"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	"github.com/sparkwing-dev/sparkwing/internal/store"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// OwnerStore is the transactional boundary used by every run-host placement.
// Its methods are the Tenant contracts; hosts never append lifecycle events.
type OwnerStore interface {
	reconciler
	expansionStore
	ReadSnapshot(context.Context, string) (store.RunSnapshot, error)
	ReadNode(context.Context, runspec.NodeRef) (runstate.NodeRow, error)
	RenewNodeClaim(context.Context, runspec.NodeRef, runstate.Actor) (runstate.LeaseBeat, error)
	ReleaseEvaluation(context.Context, runspec.NodeRef, runstate.Actor) (runstate.Applied, error)
	AcceptPlan(context.Context, store.PlanAcceptance) (store.AcceptedPlan, error)
	TransitionRun(context.Context, runstate.RunTransition) (runstate.Applied, error)
	TransitionNode(context.Context, store.NodeCommand) (runstate.Applied, error)
	FinishRunAndUnit(context.Context, runstate.FinishRunRequest) (runstate.Applied, error)
}

// OwnerPlanning supplies checkout facts and SDK planning without replacing intake.
type OwnerPlanning struct {
	Declarations runspec.CheckoutDeclarations
	Resolved     runspec.Resolved
	Planning     PlanningInput
	Plan         func(context.Context) (json.RawMessage, error)
	Resolve      func(nodewire.PlanDoc) (runspec.Resolved, error)
}

// ownerLayerResult proposes a store transition that ends this scheduling pass.
type ownerLayerResult struct {
	Transition store.NodeCommand
}

// OwnerHost coordinates the frozen lifecycle with source, SDK and placement adapters.
// Project and Decide default to the shared store functions. Wait must catch up
// against the snapshot's persisted state sequences before waiting for notification.
// OwnerPolicy implements one owner decision; it is required before
// dispatch so an unwired policy cannot silently permit execution.
// Source supplies the shared acquisition path. Acquire may replace it with a
// trusted adapter that uses RunInput's sealed request and persisted acceptance.
type OwnerHost struct {
	JobDurations       func(context.Context, string) (map[string]int64, error)
	executionAdmission StartGate
	Snapshots          CapturedEnvironmentLoader
	Store              OwnerStore
	Lease              lease.Keeper
	// Renew reports current compute through the authenticated unit renewal transaction.
	Renew       func(context.Context, runstate.Actor, bool) (runstate.LeaseBeat, error)
	Computing   func(string) bool
	Source      source.Options
	Acquire     func(context.Context, RunInput) (*source.Entry, error)
	Prepare     func(context.Context, RunInput, *source.Entry) (OwnerPlanning, error)
	Planner     *SDKPlanner
	Planning    PlanningInput
	Project     func(store.RunSnapshot) (store.ScheduleSnapshot, error)
	Decide      func(store.ScheduleSnapshot) store.ScheduleDecision
	Wait        func(context.Context, store.RunSnapshot) error
	Debug       DebugBoundaryWaiter
	DebugPolicy OwnerPolicy
	SkipPolicy  OwnerPolicy
	Local       func(runstate.NodeRow) bool
	// AdoptClaim retains the private award for per-attempt process delegation.
	AdoptClaim     func(context.Context, runstate.ReconciledNode) error
	Delegator      OwnerDelegator
	ExpansionActor func(context.Context, RunInput, runstate.NodeRow) (runstate.Actor, error)
	Executor       NodeHost
	Expand         func(context.Context, EvaluationInput, runstate.NodeRow, StorageBinding) (json.RawMessage, runspec.SecretRegistration, *store.ExpansionFailure, error)
	// Masker shares the source and SDK secret registry and protects returned errors.
	Masker *secrets.Masker
	// Masks serializes accepted identifiers with the shared process service registry.
	Masks *MaskRegistry
}

var (
	_ RunHost    = (*OwnerHost)(nil)
	_ OwnerStore = (*store.Tenant)(nil)
)

// Run requires an initial successful renewal before acquiring source or resuming work.
// It joins every executor and renewal before returning, including error paths.
func (h *OwnerHost) Run(parent context.Context, input RunInput) (completion RunCompletion, err error) {
	bound := *h
	h = &bound
	if h.Masks == nil && h.Masker != nil {
		h.Masks = NewMaskRegistry(h.Masker)
	}
	if h.Store == nil || h.Wait == nil || h.Masker == nil || h.Renew == nil {
		return completion, errors.New("run host requires store, unit renewal, state follower and masking adapters")
	}
	defer func() {
		if cause := context.Cause(parent); cause != nil && !errors.Is(err, cause) {
			err = errors.Join(cause, err)
		}
		err = maskHostError(err, h.Masker)
	}()
	if input.RunID == "" || input.RequestHash == "" || input.Owner.Kind != runstate.ActorRunHost || input.Owner.Owner.RunID != runspec.RunID(input.RunID) {
		return completion, errors.New("run host requires a bound owner and sealed request")
	}
	if h.Lease.Interval <= 0 || h.Lease.Lease <= h.Lease.Interval {
		return completion, errors.New("run host requires a positive renewal interval below its lease")
	}
	if input.Accepted != nil {
		if err := h.Masks.initializeSeal(*input.Accepted); err != nil {
			return completion, err
		}
	}
	var request runspec.Request
	if h.Masks != nil && json.Unmarshal(input.SealedRequest, &request) == nil {
		if err := h.Masks.initialize(runspec.SealedRequest{Request: request}, nil, nil, nil, nil); err != nil {
			return completion, err
		}
	}
	var preparing atomic.Bool
	preparing.Store(true)
	var unaccepted atomic.Bool
	unaccepted.Store(input.Accepted == nil)
	ctx, stop := h.keepOwner(parent, input.Owner, func() bool {
		return preparing.Load() || h.Computing != nil && h.Computing(input.RunID)
	}, unaccepted.Load)
	defer stop()
	// safety: cancellation must retain the first snapshot's accepted-work fence and finish authority.
	snapshot, err := h.Store.ReadSnapshot(lease.ExecutionContext(ctx), input.RunID)
	if err != nil {
		return completion, err
	}
	if err := ownerRequestMatches(input, snapshot.Run); err != nil {
		return completion, err
	}
	if err := context.Cause(ctx); err != nil {
		return completion, h.preparationFailure(ctx, input, snapshot.Run, err)
	}
	if snapshot.Run.Spec == nil && snapshot.Run.CancelRequestedAt != nil {
		return completion, h.preparationFailure(ctx, input, snapshot.Run, &lease.CancelError{Reason: snapshot.Run.CancelReason})
	}
	if err := h.Masks.initialize(snapshot.Run.Request, nil, nil, nil, nil); err != nil {
		return completion, err
	}
	if snapshot.Run.Spec != nil {
		unaccepted.Store(false)
		if err := runspec.CheckMaskingSeal(*snapshot.Run.Spec); err != nil {
			return completion, err
		}
		persisted, err := ownerAccepted(snapshot.Run)
		if err != nil {
			return completion, err
		}
		if input.Accepted != nil && !reflect.DeepEqual(*input.Accepted, persisted) {
			return completion, errors.New("resume differs from persisted acceptance")
		}
		input.Accepted = &persisted
		if _, err := selectionSkips(persisted.Plan, snapshot.Run.Spec.Resolved.Settings.Options); err != nil {
			return completion, err
		}
		if err := h.Masks.initializeSnapshot(snapshot, persisted); err != nil {
			return completion, err
		}
	} else if input.Accepted != nil {
		return completion, errors.New("resume has no persisted acceptance")
	}
	entry, err := h.acquire(ctx, input, snapshot.Run)
	if entry != nil {
		defer func(planning *source.Entry) { err = errors.Join(err, planning.Close()) }(entry)
	}
	if cause := context.Cause(ctx); cause != nil {
		err = errors.Join(err, cause)
	}
	if err != nil {
		return completion, h.preparationFailure(ctx, input, snapshot.Run, err)
	}
	if entry == nil {
		return completion, h.preparationFailure(ctx, input, snapshot.Run, errors.New("source acquisition returned no entry"))
	}
	accepted, err := h.accept(ctx, input, snapshot.Run, entry)
	if err != nil {
		return completion, err
	}
	if snapshot.Run.Spec == nil {
		slog.InfoContext(ctx, "run plan sealed", "run_id", input.RunID)
	}
	unaccepted.Store(false)
	var sealed runspec.Spec
	if err := json.Unmarshal(accepted.Spec, &sealed); err != nil {
		return completion, err
	}
	if h.Acquire == nil && snapshot.Run.Spec == nil && (snapshot.Run.Request.Request.Source.CommittedCheckout || entry.DecidedForRetry()) {
		row := snapshot.Run
		row.Spec = &sealed
		entry, err = h.acquire(ctx, input, row)
		if entry != nil {
			defer func() { err = errors.Join(err, entry.Close()) }()
		}
		if err != nil {
			return completion, err
		}
	}
	if err := builtcode.Check(sealed.Resolved.Code, entry.Code); err != nil {
		return completion, executorError(hosterr.SpecDrift, err.Error())
	}
	if snapshot.Run.State == runstate.RunPending {
		_, err = h.Store.TransitionRun(ctx, runstate.RunTransition{RunID: runspec.RunID(input.RunID), To: runstate.RunRunning, Actor: input.Owner, Cause: runstate.RunStart})
		if err != nil {
			return completion, err
		}
	}
	preparing.Store(false)
	Prepared(ctx)
	schedule := func(ctx context.Context) (RunCompletion, error) {
		return h.schedule(ctx, input, accepted, entry, snapshot)
	}

	return schedule(ctx)
}

func (h *OwnerHost) acquire(ctx context.Context, input RunInput, row store.RunRow) (*source.Entry, error) {
	if h.Acquire != nil {
		return h.Acquire(ctx, input)
	}
	var spec source.Spec
	var err error
	if row.Spec == nil {
		spec, err = source.ForRequest(row.Request)
	} else {
		spec, err = source.ForExecution(*row.Spec)
	}
	if err != nil {
		return nil, err
	}
	options := h.Source
	options.Lineage = row.Lineage
	if row.Spec != nil {
		options.Run = input.RunID
	}
	options.Base, err = capturedBase(ctx, options.Base, h.Snapshots, row.Request.Request.Env)
	if err != nil {
		return nil, err
	}
	if options.Engines == nil && input.Engines != nil {
		options.Engines = input.Engines
	}
	return source.Acquire(ctx, spec, options)
}

func (h *OwnerHost) keepOwner(parent context.Context, actor runstate.Actor, computing, unaccepted func() bool) (context.Context, func()) {
	owner := *h
	owner.Renew = func(ctx context.Context, actor runstate.Actor, computing bool) (runstate.LeaseBeat, error) {
		beat, err := h.Renew(ctx, actor, computing)
		// safety: the scheduler must retain its lease while cancelled work drains and the run finishes.
		beat.CancelRequested = beat.CancelRequested && unaccepted()
		return beat, err
	}
	return owner.keepUnit(parent, actor, computing)
}

func (h *OwnerHost) keepUnit(parent context.Context, actor runstate.Actor, computing func() bool) (context.Context, func()) {
	keeper := h.Lease
	keeper.Identity = lease.Identity{Role: "OWNER", Unit: string(actor.Owner.Kind), Run: string(actor.Owner.RunID), Node: string(actor.Owner.SourceNodeID), Generation: int64(actor.Owner.Generation)}
	keeper.Renew = func(ctx context.Context) (lease.Beat, error) {
		beat, err := h.Renew(ctx, actor, computing())
		return lease.Beat{ExpiresAt: beat.ExpiresAt, CancelRequested: beat.CancelRequested, CancelReason: beat.CancelReason, Watched: beat.Watched, WatchedNodes: beat.WatchedNodes}, err
	}
	return startHostKeeper(parent, keeper)
}

func ownerRequestMatches(input RunInput, row store.RunRow) error {
	if row.ID != input.RunID || string(row.Request.Hash) != input.RequestHash {
		return errors.New("run host request does not match persisted intake")
	}
	var request runspec.Request
	if err := json.Unmarshal(input.SealedRequest, &request); err != nil {
		return fmt.Errorf("decode sealed request: %w", err)
	}
	if !reflect.DeepEqual(request, row.Request.Request) {
		return errors.New("run host cannot replace sealed intake fields")
	}
	if row.Owner == nil || *row.Owner != input.Owner.Owner {
		return errors.New("run host owner does not match persisted authority")
	}
	return nil
}

func (h *OwnerHost) accept(ctx context.Context, input RunInput, row store.RunRow, entry *source.Entry) (AcceptedRun, error) {
	if err := context.Cause(ctx); err != nil {
		return AcceptedRun{}, h.preparationFailure(ctx, input, row, err)
	}
	if row.Spec != nil {
		accepted, err := ownerAccepted(row)
		if err != nil {
			return AcceptedRun{}, err
		}
		if input.Accepted != nil && !reflect.DeepEqual(*input.Accepted, accepted) {
			return AcceptedRun{}, errors.New("resume differs from persisted acceptance")
		}
		return accepted, nil
	}
	if input.Accepted != nil {
		return AcceptedRun{}, errors.New("resume has no persisted acceptance")
	}
	started := time.Now()
	prepared, err := h.prepare(ctx, input, row.Request, entry)
	h.Source.RecordTiming(ctx, "describe", started, err == nil, false)
	if err != nil {
		return AcceptedRun{}, h.preparationFailure(ctx, input, row, err)
	}
	guards := prepared.Resolved.Guards
	if !guards.Passed && (len(guards.When)+len(guards.Unless) != 0 || guards.Reason != "") {
		prepared.Plan = func(context.Context) (json.RawMessage, error) { return json.RawMessage(`{"jobs":[]}`), nil }
	}
	if err := h.Masks.initialize(row.Request, &prepared.Resolved, nil, nil, nil); err != nil {
		return AcceptedRun{}, err
	}
	if h.Masks != nil {
		prepared.Planning.Validation.Secrets = planningSecrets{prior: prepared.Planning.Validation.Secrets, masker: h.Masks.masker}
	}
	started = time.Now()
	plan, err := planInitial(ctx, prepared.Planning, prepared.Plan)
	h.Source.RecordTiming(ctx, "plan", started, err == nil, false)
	if err != nil {
		return AcceptedRun{}, h.preparationFailure(ctx, input, row, err)
	}
	jobSkips, err := selectionSkips(plan.Plan, row.Request.Request.Options)
	if err != nil {
		return AcceptedRun{}, h.preparationFailure(ctx, input, row, err)
	}
	if prepared.Resolve != nil {
		prepared.Resolved, err = prepared.Resolve(plan.Plan)
		if err != nil {
			return AcceptedRun{}, h.preparationFailure(ctx, input, row, err)
		}
	}
	if err := unapprovedRisk(plan.Plan, prepared.Resolved.Settings.Options, jobSkips); err != nil {
		return AcceptedRun{}, h.preparationFailure(ctx, input, row, err)
	}
	if row.Request.Request.SecretArgs.Set {
		for _, name := range row.Request.Request.SecretArgs.Value {
			if !slices.Contains(prepared.Resolved.SecretArgs, name) {
				prepared.Resolved.SecretArgs = append(prepared.Resolved.SecretArgs, name)
			}
		}
	}
	prepared.Resolved.Code = builtcode.Decide(entry.Engine.Identity, entry.Code)
	var accepted store.AcceptedPlan
	commit := func() error {
		accepted, err = h.Store.AcceptPlan(ctx, store.PlanAcceptance{RunID: input.RunID, Actor: input.Owner, Seal: runspec.SealInput{
			Request: row.Request, Declarations: prepared.Declarations, Resolved: prepared.Resolved, Plan: plan.CanonicalPlan,
		}})
		return err
	}
	if h.Masks != nil {
		err = h.Masks.acceptResolvedPlan(plan.Plan, prepared.Declarations, prepared.Resolved.Settings, commit)
	} else {
		err = commit()
	}
	if err != nil {
		var refusal *apierr.Error
		if errors.As(err, &refusal) && (refusal.Code == apierr.PlanInvalid || refusal.Code == hosterr.SecretInIdentifier) {
			return AcceptedRun{}, h.preparationFailure(ctx, input, row, err)
		}
		if errors.As(err, &refusal) && refusal.Code == hosterr.IllegalTransition {
			snapshot, readErr := h.Store.ReadSnapshot(lease.ExecutionContext(ctx), input.RunID)
			if readErr == nil && snapshot.Run.CancelRequestedAt != nil {
				return AcceptedRun{}, h.preparationFailure(ctx, input, snapshot.Run, &lease.CancelError{Reason: snapshot.Run.CancelReason})
			}
		}
		return AcceptedRun{}, err
	}
	if !reflect.DeepEqual(accepted.Spec.Request, row.Request) || accepted.PlanHash != string(plan.PlanHash) {
		return AcceptedRun{}, errors.New("acceptance changed sealed request or planned declarations")
	}
	row.Spec, row.Plan, row.PlanHash = &accepted.Spec, accepted.Plan, accepted.PlanHash
	return ownerAccepted(row)
}

func (h *OwnerHost) preparationFailure(ctx context.Context, input RunInput, row store.RunRow, failure error) error {
	// safety: accepted topology may have live remote work; only unaccepted setup can finish here.
	if row.Spec != nil {
		return failure
	}
	reason := string(apierr.PlanFailed)
	// safety: the masker already holds the intake secret arguments and, once the source fetch authenticated, its git
	// credential and Basic header; source and bundle errors also drop git output and signed URLs before they get here.
	message := boundedNodeErrText(h.Masker.Mask(failure.Error()))
	var cancelled *lease.CancelError
	if errors.As(failure, &cancelled) {
		reason, message = string(hosterr.ReasonCancelled), "cancellation requested"
	}
	if cause := context.Cause(ctx); cause != nil {
		if !errors.As(cause, &cancelled) {
			return errors.Join(failure, cause)
		}
		reason = string(hosterr.ReasonCancelled)
		message = "cancellation requested"
	}
	finishCtx, cancel := context.WithTimeout(lease.ExecutionContext(ctx), limits.HeartbeatTimeout)
	defer cancel()
	_, err := h.Store.FinishRunAndUnit(finishCtx, runstate.FinishRunRequest{
		Unit: input.Owner.Owner,
		Transition: runstate.RunCompletion{
			RunID: runspec.RunID(input.RunID), Actor: input.Owner,
			Cause: runstate.RunFinish, Reason: reason, MaskedError: message,
		},
	})
	return errors.Join(failure, err)
}

func ownerAccepted(row store.RunRow) (AcceptedRun, error) {
	if row.Spec == nil || row.Spec.Hash == "" || row.PlanHash == "" || string(row.Spec.PlanHash) != row.PlanHash {
		return AcceptedRun{}, errors.New("store returned an incomplete run seal")
	}
	result := AcceptedRun{RunID: row.ID, SpecHash: string(row.Spec.Hash), PlanHash: row.PlanHash}
	var err error
	result.Spec, err = json.Marshal(row.Spec)
	if err != nil {
		return AcceptedRun{}, err
	}
	if err = json.Unmarshal(row.Plan, &result.Plan); err != nil {
		return AcceptedRun{}, fmt.Errorf("decode accepted plan: %w", err)
	}
	return result, nil
}

// OwnerPolicy evaluates one owner decision before dispatch.
type OwnerPolicy func(context.Context, EvaluationInput, runstate.NodeRow, StorageBinding) (ownerLayerResult, error)
