package nodehost

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/engine"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/internal/nodeproto"
	"github.com/sparkwing-dev/sparkwing/internal/releaseasset"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/secrets"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	"github.com/sparkwing-dev/sparkwing/internal/store"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// EvaluationStore exposes accepted declarations without granting state writes.
type EvaluationStore interface {
	ReadNode(context.Context, runspec.NodeRef) (runstate.NodeRow, error)
	ReadSnapshot(context.Context, string) (store.RunSnapshot, error)
}

// EvaluationInput binds owner-side code to accepted declarations. RouteBinding
// must be delegated from the live owner or eval unit, never an ended source claim.
// Replay contains recorded ancestor outputs when this job was itself generated.
type EvaluationInput struct {
	processRevoke func() error
	Engine        engine.Resolved
	Accepted      AcceptedRun
	NodeID        string
	Generation    int64
	SpecHash      string
	Entry         *source.Entry
	GrantedRunner nodewire.RunnerIdentity
	RouteBinding  nodewire.ProcessBinding
	Replay        []GeneratorReplay
	Storage       StorageBinding
}

// evaluationDependencies connects the evaluator to the same engine, protocol and
// validation boundaries as execution. ReadOutput must authorize the persisted
// terminal generation and return its recorded JSON, including explicit null.
// Bind delegates a fresh process bearer; the host revokes it before joining and cleanup.
// Start owns run-log attribution, masking and environment. Bound input requires Bind.
// ChildContext applies the shared deadline policy to approval predicates.
type evaluationDependencies struct {
	Store        EvaluationStore
	Bind         func(context.Context, EvaluationInput) (ProcessGrant, error)
	Start        func(context.Context, EvaluationInput) (ExecutorProcess, error)
	EnsureEngine func(context.Context, engineid.Identity, releaseasset.Target) (engine.Resolved, error)
	ChildContext func(context.Context, time.Duration, time.Duration) (context.Context, context.CancelFunc, error)
	Validation   nodeproto.ValidationContext
	ReadOutput   func(context.Context, runspec.NodeRef, int64) (json.RawMessage, error)
	Masker       *secrets.Masker
	Masks        *MaskRegistry
}

// OwnerEvaluator reconstructs accepted code and evaluates owner closures. It
// never executes a job body or writes topology; OwnerHost submits its result.
type OwnerEvaluator struct {
	deps evaluationDependencies
	sdkCode
}

// newOwnerEvaluator requires explicit authority, output and process adapters.
func newOwnerEvaluator(deps evaluationDependencies) (*OwnerEvaluator, error) {
	if deps.Store == nil || deps.Start == nil || deps.EnsureEngine == nil || deps.Masker == nil {
		return nil, errors.New("owner evaluator requires store, process, engine and masking adapters")
	}
	if deps.Masks == nil {
		deps.Masks = NewMaskRegistry(deps.Masker)
	}
	if deps.Masks.masker != deps.Masker {
		return nil, errors.New("host requires one shared masking registry")
	}
	if deps.ChildContext == nil {
		deps.ChildContext = limits.ChildContext
	}
	return &OwnerEvaluator{deps: deps, sdkCode: sdkCode{Store: deps.Store, ReadOutput: deps.ReadOutput, Validation: deps.Validation}}, nil
}

// Expand evaluates every declared generator from the source's recorded output
// in one reconstructed SDK process. Failed evaluation returns only a masked
// failure; cancellation and stale input leave the barrier to the live owner.
func (h *OwnerEvaluator) evaluateExpansion(ctx context.Context, input EvaluationInput) (body json.RawMessage, registration runspec.SecretRegistration, failure *store.ExpansionFailure, err error) {
	defer func() { err = maskHostError(err, h.deps.Masker) }()
	if err := h.deps.Masks.initializeSeal(input.Accepted); err != nil {
		return nil, runspec.SecretRegistration{}, nil, err
	}
	if err := context.Cause(ctx); err != nil {
		return nil, runspec.SecretRegistration{}, nil, err
	}
	spec, row, job, err := h.accepted(ctx, input)
	if err != nil {
		return nil, runspec.SecretRegistration{}, nil, err
	}
	// safety: a run recorded by v0.99.0 can still hold a generator settled as memoized, at generation zero, to expand.
	if row.Generation < 0 || row.Status != runstate.StatusDone || (row.Outcome != runstate.NodeSuccess && row.Outcome != runstate.NodeMemoized) || row.Expansion != runstate.ExpansionExpected || len(job.Closures.Generate) == 0 {
		return nil, runspec.SecretRegistration{}, nil, executorError(hosterr.IllegalTransition, "expansion requires a successful source with expected generators")
	}
	bounded, cancel, err := h.deps.ChildContext(ctx, row.Execution.Timeout.Value, 0)
	if err != nil {
		return nil, runspec.SecretRegistration{}, nil, err
	}
	defer cancel()
	output, err := h.readResult(bounded, row, input.Storage)
	if err == nil && !json.Valid(output) {
		err = executorError(apierr.ProtocolError, "generator source output is missing or invalid JSON")
	}
	generatorStarted := false
	if err == nil {
		body, registration, generatorStarted, err = h.expand(bounded, input, spec, job, output)
	}
	if cause := context.Cause(ctx); cause != nil {
		return nil, runspec.SecretRegistration{}, nil, errors.Join(cause, err)
	}
	if cause := context.Cause(bounded); cause != nil {
		err = errors.Join(executorError(hosterr.DeadlineExceeded, "generator evaluation did not finish within its job timeout"), cause, err)
	}
	if err != nil {
		code := evaluationCode(err, generatorStarted)
		if !generatorStarted && evaluationUndecided(code) {
			return nil, runspec.SecretRegistration{}, nil, err
		}
		return nil, runspec.SecretRegistration{}, &store.ExpansionFailure{Code: code, MaskedError: generatorFailureMessage}, nil
	}
	return body, registration, nil, nil
}

func (h *OwnerEvaluator) accepted(ctx context.Context, input EvaluationInput) (runspec.Spec, runstate.NodeRow, nodewire.JobSpec, error) {
	var spec runspec.Spec
	var row runstate.NodeRow
	var job nodewire.JobSpec
	if err := h.deps.Masks.initializeAccepted(ctx, h.Store, input.Accepted); err != nil {
		return spec, row, job, err
	}
	if input.Accepted.RunID == "" || input.NodeID == "" || input.SpecHash == "" || input.Entry == nil {
		return spec, row, job, errors.New("evaluation requires accepted source and job identity")
	}
	if err := json.Unmarshal(input.Accepted.Spec, &spec); err != nil || input.Accepted.SpecHash == "" || string(spec.Hash) != input.Accepted.SpecHash || string(spec.PlanHash) != input.Accepted.PlanHash {
		return spec, row, job, executorError(hosterr.SpecDrift, "evaluation does not match the accepted run seal")
	}
	if !reflect.DeepEqual(spec.Resolved.Engine, input.Engine.Identity) || !reflect.DeepEqual(input.Entry.Engine.Identity, input.Engine.Identity) {
		return spec, row, job, executorError(hosterr.SpecDrift, "evaluation must use the sealed engine")
	}
	if input.RouteBinding.RunID != input.Accepted.RunID || input.RouteBinding.JobID != input.NodeID {
		return spec, row, job, executorError(hosterr.SpecDrift, "evaluation binding does not match the accepted job")
	}
	hash, err := runspec.CanonicalHash(input.Accepted.Plan)
	if err != nil {
		return spec, row, job, err
	}
	if string(hash) != input.Accepted.PlanHash {
		return spec, row, job, executorError(hosterr.PlanDrift, "evaluation plan does not match its accepted hash")
	}
	row, err = h.Store.ReadNode(ctx, runspec.NodeRef{RunID: runspec.RunID(input.Accepted.RunID), NodeID: runspec.NodeID(input.NodeID)})
	if err != nil {
		return spec, row, job, err
	}
	if row.Ref.RunID != runspec.RunID(input.Accepted.RunID) || row.Ref.NodeID != runspec.NodeID(input.NodeID) || row.Generation != runspec.ClaimGeneration(input.Generation) || row.SpecHash != input.SpecHash {
		return spec, row, job, executorError(hosterr.SpecDrift, "evaluation source differs from persisted identity")
	}
	if err = json.Unmarshal(row.Spec, &job); err != nil || job.ID != input.NodeID {
		return spec, row, job, executorError(hosterr.PlanDrift, "evaluation source declaration is invalid")
	}
	hash, err = runspec.CanonicalHash(job)
	if err != nil {
		return spec, row, job, err
	}
	if string(hash) != row.SpecHash {
		return spec, row, job, executorError(hosterr.PlanDrift, "evaluation source differs from its accepted hash")
	}
	return spec, row, job, nil
}

func (h *OwnerEvaluator) expand(ctx context.Context, input EvaluationInput, spec runspec.Spec, job nodewire.JobSpec, output json.RawMessage) (body json.RawMessage, registration runspec.SecretRegistration, generated bool, err error) {
	err = h.evaluateProcess(ctx, input, spec, func(session *executorSession, code NodeInput) error {
		snapshot, err := h.Store.ReadSnapshot(ctx, code.Accepted.RunID)
		if err != nil {
			return err
		}
		generated = true
		body, registration, err = h.expansionBody(ctx, session, code, snapshot, spec, job, output)
		return err
	})
	if err != nil {
		return nil, runspec.SecretRegistration{}, generated, err
	}
	return body, registration, generated, nil
}

func (h *OwnerEvaluator) expansionBody(ctx context.Context, session *executorSession, code NodeInput, snapshot store.RunSnapshot, spec runspec.Spec, job nodewire.JobSpec, output json.RawMessage) (json.RawMessage, runspec.SecretRegistration, error) {
	if snapshot.Run.ID != code.Accepted.RunID {
		return nil, runspec.SecretRegistration{}, executorError(hosterr.SpecDrift, "expansion snapshot belongs to another run")
	}
	validation := h.Validation
	validation.Expansion, validation.SourceJob = true, code.NodeID
	validation.ExistingConcurrency = code.Accepted.Plan.Concurrency
	validation.ExistingJobs = make([]nodewire.JobSpec, 0, len(snapshot.Nodes))
	for _, row := range snapshot.Nodes {
		var existing nodewire.JobSpec
		if err := json.Unmarshal(row.Spec, &existing); err != nil || row.Ref.RunID != runspec.RunID(code.Accepted.RunID) || row.Ref.NodeID != runspec.NodeID(existing.ID) {
			return nil, runspec.SecretRegistration{}, executorError(hosterr.PlanDrift, "expansion snapshot has invalid declarations")
		}
		validation.ExistingJobs = append(validation.ExistingJobs, existing)
	}
	body, err := h.generate(ctx, session, code, job, output)
	if err != nil {
		return nil, runspec.SecretRegistration{}, err
	}
	plan, err := nodeproto.ValidatePlan(body, validation)
	if err != nil {
		return nil, runspec.SecretRegistration{}, err
	}
	if err := nodeproto.ValidateJobArgumentNamespace(spec.Resolved.ArgumentDeclarations, append(validation.ExistingJobs, plan.Jobs...)); err != nil {
		return nil, runspec.SecretRegistration{}, err
	}
	matcher := h.deps.Masks
	if session.masks != nil {
		matcher = session.masks
	}
	if err := nodeproto.VisitPlanIdentifiers(plan, func(value, path string) error {
		return nodeproto.ValidateIdentifierSecret(value, path, matcher)
	}); err != nil {
		return nil, runspec.SecretRegistration{}, err
	}
	registration, err := generatorRegistration(spec, session.arguments)
	return body, registration, err
}

var _ EvaluationStore = (*store.Tenant)(nil)
