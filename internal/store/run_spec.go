package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/sourceurl"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// FetchedRepository is a GitHub repository id and the owner/name the App
// lookup that proved it reported; Name may be empty. Ref and SHA are the
// qualified branch or tag head the App resolved and the run's code ran at, or
// both empty when its code ran at another commit or no single ref was resolved.
type FetchedRepository struct {
	ID   int64
	Name string
	Ref  string
	SHA  string
}

// IntakeRequest carries client input and server-derived tagged authority, re-resolved
// by C2 in the intake transaction. CapabilityPrefix is only a claim fence and
// cannot replace a session parent. Verified App facts come from the delivery ID.
// Intent, when set, is Request before server-side source resolution and is the
// idempotency digest input, so replay never depends on Git state.
type IntakeRequest struct {
	SubmittedEnv       map[string][]byte `json:"-"`
	Authority          capability.AuthorityRef
	Request            runspec.Request
	Intent             *runspec.Request
	IdempotencyKey     string
	CapabilityPrefix   string
	LocalSecrets       map[string]string `json:"-"`
	VerifiedDeliveryID string
	// FetchedRepository is the GitHub repository the controller fetches this
	// run's code from through the team's App installation; only the controller
	// sets it, never a request body.
	FetchedRepository FetchedRepository `json:"-"`
	// RepositoryPlacement is the policy the controller read from the proven
	// repository's verified default branch; intake seals it only when it also
	// seals repository proof.
	RepositoryPlacement      *runspec.RepositoryPlacement `json:"-"`
	SourceCredentialVerified bool                         `json:"-"`
	UnverifiedReason         string                       `json:"-"`
	RetryMode                string
	// OriginMachine is a short-lived proof of the submitting machine's runner credential; intake verifies it and seals
	// only the machine's name.
	OriginMachine string `json:"-"`
}

// AdmissionResult includes execution inputs and a member projection built under the admission transaction.
type AdmissionResult struct {
	RunID                string
	Number               int64
	Request              runspec.SealedRequest
	Inputs               runspec.Display
	OwnerUnit            *runstate.OwnerLeaseRef
	HereCapabilityPrefix string
	// HereBearer reaches only the requesting host; C2 owns its encoding and it never enters persisted run JSON.
	HereBearer []byte `json:"-"`
	Replayed   bool
}

// PlanAcceptance binds the second seal and C3 plan to a live owner, or a live run-bound publisher for publish intake.
type PlanAcceptance struct {
	RunID string
	Actor runstate.Actor
	Seal  runspec.SealInput
	// WithoutHook resolves settings as a planner that cannot see the sealed hook does. The hook stays sealed.
	WithoutHook bool
}

// AcceptedPlan is immutable after its first commit; an identical resubmission is replayed.
type AcceptedPlan struct {
	Spec     runspec.Spec
	Plan     json.RawMessage
	PlanHash string
	Owner    *runstate.OwnerLeaseRef
	Replayed bool
}

// ExpansionSubmission uses owner or eval authority after the source job's claim has ended.
// Exactly one of a nonempty Body or Failure is required. An empty successful
// expansion is an explicit jobs array, never an omitted or null body.
type ExpansionSubmission struct {
	Source           runspec.NodeRef
	SourceGeneration runspec.ClaimGeneration
	Actor            runstate.Actor
	Body             json.RawMessage
	Registration     runspec.SecretRegistration
	Failure          *ExpansionFailure
}

// ExpansionFailure resolves the barrier without inventing generated topology on a generator error.
type ExpansionFailure struct {
	Code        apierr.Code
	MaskedError string
}

// AcceptedExpansion reports persisted topology; deterministic code reconstruction must reproduce each SpecHash.
type AcceptedExpansion struct {
	Source           runspec.NodeRef
	SourceGeneration runspec.ClaimGeneration
	State            runstate.ExpansionState
	BodyHash         string
	Nodes            []runstate.NodeRow
	Replayed         bool
}

// AdmitRun is the only intake for local, remote, retry, child and published runs.
// It derives authority in the transaction; pool access is decided at each use, not here.
// Published runs receive no executable owner unit.
// A nonempty idempotency key is scoped by server-derived team, principal and pipeline.
// The canonical input digest (including retry lineage) and key commit on runs for
// executable and published intake alike. Same key/body returns the original result;
// a changed body conflicts. An empty key requests a distinct invocation.
// Verified App redeliveries return the original run for that delivery and pipeline,
// including when the caller supplies no idempotency key.
// Retry intake loads Lineage.RetryOf from this Tenant, preserves code and inputs,
// and keeps the source's sealed writer; the retrier is recorded only in lineage.
// The new execution ID stays outside the source envelope.
func (t *Tenant) AdmitRun(ctx context.Context, request IntakeRequest) (AdmissionResult, error) {
	var result AdmissionResult
	var installed *localRunSecrets
	var key localSecretKey
	err := t.s.inTx(ctx, func(tx *storeTx) error {
		t.s.uninstallLocalSecrets(key, &installed)
		var err error
		result, err = admitRun(ctx, tx, t.team, request, tx.now(ctx))
		if err == nil {
			key = localSecretKey{t.team, result.RunID}
			installed, err = t.validateAdmissionInputsTx(ctx, tx, result, request)
		}
		return err
	})
	if err != nil {
		t.s.uninstallLocalSecrets(key, &installed)
		return AdmissionResult{}, err
	}
	return result, nil
}

// AcceptPlan validates C3 plan and restricted checkout declarations, then resolves
// C4 settings from the stored first seal, ceilings, both checkout layers and code.
// Seal.Declarations carries both layers; resolved proposals must match
// the independently resolved winners. It commits Spec.Declarations with the second
// seal so expansion and retry never reconstruct layers from winners or current YAML.
// Declared secret preflight and node insertion share that same transaction.
// Neither a request field nor an existing seal may change; a differing sealed hash returns spec_drift.
// Published plans require live publisher authority and create importable jobs without awarding an executable claim.
func (t *Tenant) AcceptPlan(ctx context.Context, request PlanAcceptance) (AcceptedPlan, error) {
	var result AcceptedPlan
	err := t.s.inBlobTx(ctx, func(tx *storeTx) error {
		var err error
		result, err = sealRunSpecTx(ctx, tx, t.team, request, tx.now(ctx))
		if err != nil {
			return err
		}
		return persistPlanResultProofTx(ctx, tx, t.team, request)
	})
	if err != nil {
		var refused *secretPreflightError
		if errors.As(err, &refused) {
			return AcceptedPlan{}, errors.Join(err, t.s.recordSecretPreflight(ctx, t.team, request, refused))
		}
		return AcceptedPlan{}, err
	}
	return result, nil
}

// AcceptExpansion is the single writer for successful and failed generator evaluation.
// It checks Body XOR Failure, live owner/eval authority, terminal source generation,
// cancellation and the barrier in tx. Success validates declarations, resolves C4
// execution settings and persists both beside spec hashes before inserting jobs.
// Structured failures persist their code and masked error. Both forms hash their
// canonical submission and replay identically; a differing repeat is illegal_transition.
// Failed source jobs resolve to none in their terminal transition instead.
func (t *Tenant) AcceptExpansion(ctx context.Context, request ExpansionSubmission) (AcceptedExpansion, error) {
	var result AcceptedExpansion
	if (len(request.Body) == 0) == (request.Failure == nil) {
		return result, authorityError(apierr.BadRequest, "expansion requires exactly one body or failure")
	}
	if request.Failure != nil && (request.Failure.MaskedError == "" || len(request.Failure.MaskedError) > int(limits.ErrorBytes) || !slices.ContainsFunc(hosterr.Codes, func(code hosterr.Definition) bool { return code.Code == request.Failure.Code })) {
		return result, authorityError(apierr.BadRequest, "invalid expansion failure")
	}
	err := t.s.inBlobTx(ctx, func(tx *storeTx) error {
		if err := expansionAuthorityTx(ctx, tx, t.team, request); err != nil {
			return err
		}
		if err := lockStateRunTx(ctx, tx, t.team, string(request.Source.RunID)); err != nil {
			return err
		}
		snapshot, err := readSnapshotTx(ctx, tx, t.team, string(request.Source.RunID))
		if err != nil {
			return err
		}
		if snapshot.Run.Spec == nil || snapshot.Run.CancelRequestedAt != nil || snapshot.Run.State != runstate.RunRunning && snapshot.Run.State != runstate.RunPending {
			return authorityError(hosterr.IllegalTransition, "expansion run is no longer executable")
		}
		if _, err := snapshot.Scheduling(); err != nil {
			return err
		}
		source, err := readNodeTx(ctx, tx, t.team, request.Source)
		if err != nil {
			return err
		}
		if source.Status != runstate.StatusDone || !scheduleSucceeded(string(source.Outcome)) || source.Generation != request.SourceGeneration {
			return holderRefusal()
		}
		result = AcceptedExpansion{Source: request.Source, SourceGeneration: request.SourceGeneration}
		accepted, err := prepareExpansionTx(ctx, tx, t.team, request, snapshot)
		if err != nil {
			return err
		}
		result.State, result.BodyHash = accepted.state, accepted.bodyHash
		if request.Failure != nil {
			result.BodyHash = accepted.hash
		}
		if source.Expansion == result.State && source.ExpansionDigest == accepted.hash {
			result.Nodes, err = acceptedExpansionNodes(snapshot, accepted.plan)
			if err != nil {
				return err
			}
			if err := expansionAuthorityTx(ctx, tx, t.team, request); err != nil {
				return err
			}
			result.Replayed = true
			return nil
		}
		if source.Expansion != runstate.ExpansionExpected {
			return authorityError(hosterr.IllegalTransition, "expansion differs from its accepted submission")
		}
		if request.Failure == nil {
			result.Nodes, err = insertExpansionTx(ctx, tx, t.team, request, snapshot, accepted)
			if err != nil {
				return err
			}
		}
		if err := expansionAuthorityTx(ctx, tx, t.team, request); err != nil {
			return err
		}
		var registration []byte
		if accepted.registration != nil {
			registration, err = encodeExpansionRegistration(t.s, t.team, string(request.Source.RunID), string(request.Source.NodeID), *accepted.registration)
			if err != nil {
				return err
			}
		}
		storedBody, err := encodeJobArgumentBody(t.s, t.team, string(request.Source.RunID), expansionBodyArgumentsScope(string(request.Source.NodeID)), accepted.body)
		if err != nil {
			return err
		}
		tx.noteRunChange(t.team, string(request.Source.RunID))
		write, err := tx.execContext(ctx, `UPDATE nodes SET expansion=?,expansion_digest=?,expansion_body=?,expansion_registration=?,expansion_failure=? WHERE team=? AND run_id=? AND node_id=? AND generation=? AND expansion='expected'`, result.State, accepted.hash, storedBody, registration, accepted.failure, t.team, request.Source.RunID, request.Source.NodeID, request.SourceGeneration)
		if err != nil {
			return err
		}
		if count, err := write.RowsAffected(); err != nil {
			return err
		} else if count != 1 {
			return holderRefusal()
		}
		if err := settleControllerTx(ctx, tx, t.team, string(request.Source.RunID), tx.now(ctx)); err != nil {
			return err
		}
		return finishExpansionBillingTx(ctx, tx, t.team, request)
	})
	return result, err
}

func expansionAuthorityTx(ctx context.Context, tx *storeTx, team Team, request ExpansionSubmission) error {
	preliminary, err := teamAuthorityChainTx(ctx, tx, team, request.Actor.Authority, false, sameTeam)
	if err != nil {
		return err
	}
	lease := preliminary[0].principal.Capability.Binding.Expansion
	if lease == nil {
		return holderRefusal()
	}
	chain, err := teamAuthorityChainTx(ctx, tx, team, request.Actor.Authority, true, sameTeam)
	if err != nil {
		return err
	}
	c := chain[0].principal.Capability
	if c.Prefix != request.Actor.CapabilityPrefix || c.Audience != capability.Controller || !slices.Contains(c.Grants, capability.ExpansionSubmit) || c.Binding.Kind != capability.BindingNode || runspec.RunID(c.Binding.RunID) != request.Source.RunID || runspec.NodeID(c.Binding.NodeID) != request.Source.NodeID || runspec.ClaimGeneration(c.Binding.Generation) != request.SourceGeneration {
		return holderRefusal()
	}
	lease = c.Binding.Expansion
	if lease == nil {
		return holderRefusal()
	}
	var holder, prefix, status string
	var generation int64
	var until, cancelled sql.NullInt64
	switch lease.Kind {
	case capability.UnitTrigger:
		if runspec.RunID(lease.ID) != request.Source.RunID {
			return holderRefusal()
		}
		if err := lockOwnerUnitTx(ctx, tx, team, UnitRef{Kind: lease.Kind, RunID: request.Source.RunID}); err != nil {
			return err
		}
		err = tx.QueryRowContext(ctx, `SELECT status,COALESCE(claimed_by,''),capability_prefix,generation,lease_expires_at,cancel_requested_at FROM triggers WHERE team=? AND id=? AND unit_kind='trigger'`, team, lease.ID).Scan(&status, &holder, &prefix, &generation, &until, &cancelled)
		if err == nil && !slices.ContainsFunc(chain, func(node authorityNode) bool { return node.principal.Capability.Prefix == prefix }) {
			return holderRefusal()
		}
	case capability.UnitEval:
		unit, decodeErr := decodeAwardUnit(lease.Kind, lease.ID)
		if decodeErr != nil || unit.RunID != request.Source.RunID || unit.NodeID != request.Source.NodeID || runspec.ClaimGeneration(unit.SourceGeneration) != request.SourceGeneration {
			return holderRefusal()
		}
		if err := lockOwnerUnitTx(ctx, tx, team, unit); err != nil {
			return err
		}
		err = tx.QueryRowContext(ctx, `SELECT status,COALESCE(claimed_by,''),capability_prefix,generation,lease_expires_at FROM eval_units WHERE team=? AND run_id=? AND source_node_id=? AND source_generation=?`, team, request.Source.RunID, request.Source.NodeID, request.SourceGeneration).Scan(&status, &holder, &prefix, &generation, &until)
		stored := runspec.EvalFence{RunID: request.Source.RunID, SourceNodeID: request.Source.NodeID, SourceGeneration: request.SourceGeneration, Holder: holder, Generation: runspec.ClaimGeneration(generation)}
		credential := runspec.EvalFence{RunID: runspec.RunID(c.Binding.RunID), SourceNodeID: runspec.NodeID(c.Binding.NodeID), SourceGeneration: runspec.ClaimGeneration(c.Binding.Generation), Holder: lease.Holder, Generation: runspec.ClaimGeneration(lease.Generation)}
		if err == nil && (prefix != c.Prefix || request.Actor.Owner.Kind != runstate.OwnerEval || stored != request.Actor.Owner.EvalFence || request.Actor.Owner.EvalFence != credential) {
			return holderRefusal()
		}
	default:
		return holderRefusal()
	}
	if err != nil {
		return err
	}
	now := tx.now(ctx)
	if status != "claimed" && status != "running" || holder != lease.Holder || generation != lease.Generation || !until.Valid || until.Int64 <= now.UnixNano() || cancelled.Valid {
		return holderRefusal()
	}
	return nil
}

func resolveReapedExpansionTx(ctx context.Context, tx *storeTx, target expiredUnit, status string, actor runstate.Actor, now time.Time) error {
	if err := checkReaperTx(actor); err != nil {
		return err
	}
	return resolveExpansionLossTx(ctx, tx, target, status, now)
}

func resolveExpansionLossTx(ctx context.Context, tx *storeTx, target expiredUnit, status string, now time.Time) error {
	state := runstate.ExpansionFailed
	failure := &ExpansionFailure{Code: hosterr.Unavailable, MaskedError: "generator evaluator lost"}
	if status == "cancelled" {
		state, failure = runstate.ExpansionNone, nil
	}
	return resolveExpansionFailureTx(ctx, tx, target, state, failure, now)
}

func resolveExpansionFailureTx(ctx context.Context, tx *storeTx, target expiredUnit, state runstate.ExpansionState, failure *ExpansionFailure, now time.Time) error {
	source, err := readNodeTx(ctx, tx, target.team, target.ref)
	if err != nil {
		return err
	}
	if pendingApprovalPredicate(source) {
		return settleControllerTx(ctx, tx, target.team, string(target.ref.RunID), now)
	}
	body, err := json.Marshal(failure)
	if err != nil {
		return err
	}
	digest, err := stateHash(failure)
	if err != nil {
		return err
	}
	tx.noteRunChange(target.team, string(target.ref.RunID))
	write, err := tx.execContext(ctx, `UPDATE nodes SET expansion=?,expansion_failure=?,expansion_digest=? WHERE team=? AND run_id=? AND node_id=? AND generation=? AND expansion='expected'`, state, body, digest, target.team, target.ref.RunID, target.ref.NodeID, target.sourceGeneration)
	if err != nil {
		return err
	}
	count, err := write.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return holderRefusal()
	}
	return settleControllerTx(ctx, tx, target.team, string(target.ref.RunID), now)
}

func insertAdmissionTx(ctx context.Context, tx *storeTx, team Team, result AdmissionResult, snapshot admittedSnapshot, p capability.Principal, key, scope, digest string, policy IntakePolicyFacts, now time.Time) error {
	input := snapshot.request.Request
	body, err := encodeRunRequest(tx.store, team, result.RunID, snapshot.request)
	if err != nil {
		return err
	}
	lineage, err := json.Marshal(snapshot.execution)
	if err != nil {
		return err
	}
	identity, err := sourceurl.RoutingIdentity(string(input.Git.Repository.Key), input.Git.Repository.Display)
	if err != nil {
		return err
	}
	listInputs, err := json.Marshal(runspec.NewListInputs(snapshot.request, snapshot.execution.Lineage))
	if err != nil {
		return err
	}
	_, err = tx.execContext(ctx, `INSERT INTO runs(team,id,number,pipeline,status,request_json,list_inputs_json,request_hash,idempotency_scope,idempotency_key,idempotency_digest,request_sealed_at,trigger_source,git_branch,git_sha,provenance_sha,provenance_ref,repo_key,repo_display,repo_identity,retry_of,lineage_json,parent_run_id,parent_node_id,dispatch,intake_mode,admission,created_subject_kind,created_principal,created_at,claim_wait_ns,log_retention_class,log_retention_days) VALUES (?,?,?,?,'pending',?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, team, result.RunID, result.Number, input.Pipeline, body, listInputs, snapshot.request.Hash, scope, key, digest, snapshot.request.AdmittedAt.UnixNano(), input.Origin, input.Git.Ref, input.Git.SHA, snapshot.request.Provenance.SHA(), snapshot.request.Provenance.Ref(), input.Git.Repository.Key, input.Git.Repository.Display, identity, snapshot.execution.Lineage.RetryOf, lineage, snapshot.execution.Lineage.ParentRunID, snapshot.execution.Lineage.ParentJobID, input.Dispatch, input.Mode, input.Options.AdmissionClass.Value, p.Capability.Subject.Kind, p.Capability.Subject.ID, now.UnixNano(), int64(input.Options.ClaimWait.Value), policy.LogRetentionClass, policy.LogRetentionDays)
	if err != nil {
		return err
	}
	if input.Mode == runspec.IntakePublish {
		return nil
	}
	kind := capability.UnitTrigger
	if input.Dispatch == runspec.DispatchController {
		kind = capability.UnitPlan
	}
	needs, err := json.Marshal(input.Options.Requires.Value)
	if err != nil {
		return err
	}
	prefers, err := json.Marshal(input.Options.Prefers.Value)
	if err != nil {
		return err
	}
	var expires any
	if input.Options.OwnerExecutionTimeout.Set && input.Options.OwnerExecutionTimeout.Value > 0 {
		expires = now.Add(input.Options.OwnerExecutionTimeout.Value).UnixNano()
	}
	delivery, replayKey := input.Git.App.Value.DeliveryKey, appReplayKey(input)
	if snapshot.execution.Lineage.RetryOf != "" {
		delivery, replayKey = "", ""
	}
	requirements, err := persistClaimRequirementsTx(ctx, tx, team, input.Options.Requires.Value)
	if err != nil {
		return err
	}
	claimContext, err := persistClaimContextTx(ctx, tx, team, result.RunID, "", kind, requirements, nil)
	if err != nil {
		return err
	}
	_, err = tx.execContext(ctx, `INSERT INTO triggers(team,id,status,unit_kind,available_at,created_at,expires_at,needs_labels,prefers_labels,webhook_delivery,webhook_replay_key,claim_requirements,claim_context) VALUES (?,?,'pending',?,?,?,?,?,?,?,?,?,?)`, team, result.RunID, kind, now.UnixNano(), now.UnixNano(), expires, needs, prefers, delivery, replayKey, requirements, claimContext)
	return err
}

func writeAcceptedPlanTx(ctx context.Context, tx *storeTx, team Team, id string, spec runspec.Spec, body json.RawMessage, generation int64) error {
	var plan nodewire.PlanDoc
	if err := json.Unmarshal(body, &plan); err != nil {
		return err
	}
	raw, err := encodeRunSpec(tx.store, team, id, spec)
	if err != nil {
		return err
	}
	storedPlan, err := encodeJobArgumentBody(tx.store, team, id, planArgumentsScope, body)
	if err != nil {
		return err
	}
	claimProjection := claimSpecFrom(&spec)
	claimProjection.AwardRequestHash = spec.Request.Hash
	claimProjection.AwardEngine, err = json.Marshal(spec.Resolved.Engine)
	if err != nil {
		return err
	}
	claimProjection.AwardCanSkipIdleGraph = true
	for _, job := range plan.Jobs {
		if job.Approval != nil || len(job.Closures.Generate) != 0 {
			claimProjection.AwardCanSkipIdleGraph = false
			break
		}
	}
	projection, err := json.Marshal(claimProjection)
	if err != nil {
		return err
	}
	var compact []byte
	var compactRoot runspec.Hash
	var jobSeals [][]byte
	if tx.store.compactExchange && tx.dialect == DialectPostgres && claimProjection.AwardCanSkipIdleGraph && spec.Request.Request.Dispatch == runspec.DispatchController {
		compact, compactRoot, jobSeals, err = prepareCompactExchange(team, id, spec, plan, raw, storedPlan)
		if err != nil {
			return err
		}
	}
	tx.noteRunChange(team, id)
	write, err := tx.execContext(ctx, `UPDATE runs SET spec_json=?,claim_spec_json=?,compact_exchange_json=?,compact_exchange_root=?,spec_hash=?,sealed_at=?,plan_json=?,plan_hash=?,plan_accepted_generation=?,claim_wait_ns=?,admission=? WHERE team=? AND id=? AND sealed_at IS NULL`, raw, projection, compact, compactRoot, spec.Hash, spec.SealedAt.UnixNano(), storedPlan, spec.PlanHash, generation, int64(spec.Resolved.Settings.Options.ClaimWait.Value), spec.Resolved.Settings.Options.AdmissionClass.Value, team, id)
	if err != nil {
		return err
	}
	count, err := write.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return authorityError(hosterr.SpecDrift, "run already has a sealed plan")
	}
	requirements, err := persistClaimRequirementsTx(ctx, tx, team, spec.Resolved.Settings.Options.Requires.Value)
	if err != nil {
		return err
	}
	var kind capability.UnitKind
	var previousContext string
	err = tx.QueryRowContext(ctx, `SELECT unit_kind,claim_context FROM triggers WHERE team=? AND id=?`, team, id).Scan(&kind, &previousContext)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil {
		claimContext, err := persistClaimContextTx(ctx, tx, team, id, "", kind, requirements, nil)
		if err != nil {
			return err
		}
		if _, err := tx.execContext(ctx, `UPDATE triggers SET claim_requirements=?,claim_context=? WHERE team=? AND id=?`, requirements, claimContext, team, id); err != nil {
			return err
		}
		if previousContext != "" && previousContext != claimContext {
			if err := deleteUnusedClaimContextTx(ctx, tx, team, previousContext); err != nil {
				return err
			}
		}
	}

	rows := make([]runstate.NodeRow, 0, len(plan.Jobs))
	for _, job := range plan.Jobs {
		execution, ok := spec.Resolved.Settings.Jobs[job.ID]
		if !ok {
			return authorityError(apierr.PlanInvalid, "job has no resolved execution settings")
		}
		raw, err := json.Marshal(job)
		if err != nil {
			return err
		}
		hash, err := runspec.CanonicalHash(job)
		if err != nil {
			return err
		}
		expansion := runstate.ExpansionAbsent
		if len(job.Closures.Generate) > 0 {
			expansion = runstate.ExpansionExpected
		}
		rows = append(rows, runstate.NodeRow{Ref: runspec.NodeRef{RunID: runspec.RunID(id), NodeID: runspec.NodeID(job.ID)}, Status: runstate.StatusPending, Spec: raw, SpecHash: string(hash), Execution: execution, Expansion: expansion})
	}
	if err := insertNodesTx(ctx, tx, team, id, rows, jobSeals); err != nil {
		return err
	}
	snapshot, err := readSnapshotTx(ctx, tx, team, id)
	if err != nil {
		return err
	}
	_, err = snapshot.Scheduling()
	return err
}

func sealRunSpecTx(ctx context.Context, tx *storeTx, team Team, request PlanAcceptance, now time.Time) (AcceptedPlan, error) {
	var controller *runstate.Actor
	var dispatch string
	if err := tx.QueryRowContext(ctx, `SELECT dispatch FROM runs WHERE team=? AND id=?`, team, request.RunID).Scan(&dispatch); err != nil {
		return AcceptedPlan{}, err
	}
	if dispatch == string(runspec.DispatchController) {
		actor := controllerActor(request.RunID)
		controller = &actor
	}
	if err := planAuthorityTx(ctx, tx, team, request); err != nil {
		return AcceptedPlan{}, err
	}
	if err := lockStateRunTx(ctx, tx, team, request.RunID); err != nil {
		return AcceptedPlan{}, err
	}
	run, err := readRunTx(ctx, tx, team, request.RunID)
	if err != nil {
		return AcceptedPlan{}, err
	}
	if run.Spec == nil && (run.CancelRequestedAt != nil || run.FinishedAt != nil) {
		return AcceptedPlan{}, authorityError(hosterr.IllegalTransition, "run is no longer accepting plans")
	}
	spec, body, err := preparePlanSealTx(ctx, tx, team, request, run)
	if err != nil {
		return AcceptedPlan{}, err
	}
	replay := run.Spec != nil
	if replay && run.Spec.Hash != spec.Hash {
		return AcceptedPlan{}, authorityError(hosterr.SpecDrift, "plan differs from the accepted seal")
	}
	if err = planAuthorityTx(ctx, tx, team, request); err != nil {
		return AcceptedPlan{}, err
	}
	if replay && (run.FinishedAt != nil || request.Actor.Result != nil) {
		return AcceptedPlan{Spec: *run.Spec, Plan: run.Plan, PlanHash: run.PlanHash, Owner: run.Owner, Replayed: true}, nil
	}
	if run.Request.Request.Mode == runspec.IntakeExecute && dispatch == string(runspec.DispatchController) && controller == nil {
		return AcceptedPlan{}, authorityError(hosterr.Unavailable, "controller ownership lease is unavailable")
	}
	if !replay {
		if err = writeAcceptedPlanTx(ctx, tx, team, run.ID, spec, body, int64(request.Actor.Owner.Generation)); err != nil {
			return AcceptedPlan{}, err
		}
	} else {
		spec, body = *run.Spec, run.Plan
	}
	if err = planAuthorityTx(ctx, tx, team, request); err != nil {
		return AcceptedPlan{}, err
	}
	if run.Request.Request.Mode == runspec.IntakeExecute && dispatch == string(runspec.DispatchController) {
		tx.noteRunChange(team, run.ID)
		if _, err = tx.execContext(ctx, `UPDATE runs SET plan_accepted_generation=? WHERE team=? AND id=? AND plan_accepted_generation=0`, request.Actor.Owner.Generation, team, run.ID); err != nil {
			return AcceptedPlan{}, err
		}
		if err = acceptControllerPlanTx(ctx, tx, team, request, *controller, replay); err != nil {
			return AcceptedPlan{}, err
		}
		if run.State == runstate.RunPending {
			if _, err = transitionRunTx(ctx, tx, team, runstate.RunTransition{RunID: runspec.RunID(run.ID), To: runstate.RunRunning, Actor: *controller, Cause: runstate.RunStart}); err != nil {
				return AcceptedPlan{}, err
			}
		}
		if err = settleControllerTx(ctx, tx, team, run.ID, tx.now(ctx)); err != nil {
			return AcceptedPlan{}, err
		}
		// Admission locks competing work before preparation settlement takes the ledger.
		if err = settleOwnerBillingTx(ctx, tx, team, run.ID, int64(request.Actor.Owner.Generation), tx.now(ctx)); err != nil {
			return AcceptedPlan{}, err
		}
		return AcceptedPlan{Spec: spec, Plan: body, PlanHash: string(spec.PlanHash), Owner: &controller.Owner, Replayed: replay}, nil
	}
	return AcceptedPlan{Spec: spec, Plan: body, PlanHash: string(spec.PlanHash), Owner: run.Owner, Replayed: replay}, nil
}

type executionLineage struct {
	runspec.Lineage
	admissionIdentity
}

// safety: admissionIdentity stays outside source seals and public display lineage.
type admissionIdentity struct {
	AdmissionSubject capability.Subject `json:"admission_subject,omitzero"`
	AdmissionKey     string             `json:"admission_key,omitempty"`
}
