package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

// AcceptedDocumentsIdentity names the execution run, stored seals and acceptance
// generation for a run's accepted documents.
type AcceptedDocumentsIdentity struct {
	RunID       string `json:"run_id"`
	RequestHash string `json:"request_hash"`
	SpecHash    string `json:"spec_hash"`
	PlanHash    string `json:"plan_hash"`
	Generation  int64  `json:"generation"`
}

// Valid reports whether the execution run and all seals are non-empty and Generation is positive.
func (id AcceptedDocumentsIdentity) Valid() bool {
	return id.RunID != "" && id.RequestHash != "" && id.SpecHash != "" && id.PlanHash != "" && id.Generation > 0
}

// NodeStartupOmission binds send-once accepted-document omission eligibility to one
// persisted direct UnitNode award. It lives only in server-side CapabilityRecord
// storage metadata and never alters capability grants or bearer token format.
type NodeStartupOmission struct {
	Team       Team                      `json:"team"`
	RunID      string                    `json:"run_id"`
	NodeID     string                    `json:"node_id"`
	Generation int64                     `json:"generation"`
	Attempt    int64                     `json:"attempt"`
	Identity   AcceptedDocumentsIdentity `json:"identity"`
}

func validNodeStartupOmission(c capability.Capability, o NodeStartupOmission) bool {
	return c.Unit == capability.UnitNode &&
		c.Delivery == capability.DeliveryDirect &&
		(c.Issuance == capability.Award || c.Issuance == capability.Exchange) &&
		c.Binding.Kind == capability.BindingNode &&
		c.Binding.Expansion == nil &&
		string(o.Team) == c.Team &&
		o.RunID != "" && o.RunID == c.Binding.RunID &&
		o.NodeID != "" && o.NodeID == c.Binding.NodeID &&
		o.Generation > 0 && o.Generation == c.Binding.Generation &&
		o.Attempt >= 0 && o.Attempt == c.Binding.Attempt &&
		o.Identity.Valid() && o.Identity.RunID == o.RunID
}

// NodeStartupSnapshot carries one authorized, single-snapshot read of a job's
// live startup facts, its declared recovery and artifact selectors, its
// generator ancestor nodes, and the run's accepted expansions. When Omitted is
// non-nil, Snapshot.Run.Spec and Snapshot.Run.Plan were intentionally omitted
// because the stored identity matched the caller's held hint.
type NodeStartupSnapshot struct {
	Snapshot        RunSnapshot
	ArtifactSources map[string]blob.RecordKey
	RecoverySource  *runstate.NodeRow
	Omitted         *AcceptedDocumentsIdentity
}

// ReadNodeStartup authorizes the caller and reads the target job's live facts
// in a single database snapshot transaction. When the live direct node award
// carries persisted server-only StartupOmission metadata matching the caller's
// held identity and live run columns remain active and unchanged, Spec and Plan
// are omitted without selecting, decoding or hashing them.
func (t *Tenant) ReadNodeStartup(ctx context.Context, authority capability.AuthorityRef, ref runspec.NodeRef, held *AcceptedDocumentsIdentity) (result NodeStartupSnapshot, err error) {
	defer func() { err = snapshotReadError(ctx, err) }()
	tx, err := t.s.beginSnapshotReadTx(ctx)
	if err != nil {
		return NodeStartupSnapshot{}, err
	}
	defer rollbackOrLog(tx) //nolint:contextcheck // Rollback uses the context captured by beginTx.

	principal, omission, err := t.authorizeNodeStartupTx(ctx, tx, authority, ref)
	if err != nil {
		return NodeStartupSnapshot{}, err
	}
	now := tx.now(ctx)
	node, err := readNodeTx(ctx, tx, t.team, ref)
	if err != nil {
		return NodeStartupSnapshot{}, err
	}
	var job nodewire.JobSpec
	if err := json.Unmarshal(node.Spec, &job); err != nil {
		return NodeStartupSnapshot{}, persistedRunError(err)
	}

	// safety: only direct/exchanged UnitNode awards on an active job with persisted
	// server-only omission metadata bound to this exact run, node, fence, attempt and
	// held identity may take the metadata-only run read without Spec and Plan.
	c := principal.Capability
	var trustedOmission *AcceptedDocumentsIdentity
	if c.Unit == capability.UnitNode &&
		c.Delivery == capability.DeliveryDirect &&
		(c.Issuance == capability.Award || c.Issuance == capability.Exchange) &&
		node.CancelRequestedAt == nil &&
		node.FinishedAt == nil &&
		omission != nil &&
		held != nil && held.Valid() &&
		omission.Team == t.team &&
		omission.RunID == string(ref.RunID) &&
		omission.NodeID == string(ref.NodeID) &&
		omission.Generation == c.Binding.Generation &&
		omission.Attempt == c.Binding.Attempt &&
		omission.Identity == *held {
		idCopy := omission.Identity
		trustedOmission = &idCopy
	}

	run, omitted, err := readNodeStartupRunTx(ctx, tx, t.team, string(ref.RunID), trustedOmission)
	if err != nil {
		return NodeStartupSnapshot{}, err
	}

	recovery, err := readNodeRecoverySourceTx(ctx, tx, t.team, ref.RunID, job.OnFailureOf)
	if err != nil {
		return NodeStartupSnapshot{}, err
	}
	sources, err := readNodeArtifactSourcesTx(ctx, tx, t.team, ref, job.Consumes)
	if err != nil {
		return NodeStartupSnapshot{}, err
	}

	allExpansions, _, err := readAcceptedExpansionsTx(ctx, tx, t.team, string(ref.RunID))
	if err != nil {
		return NodeStartupSnapshot{}, err
	}
	// safety: preserve the legacy run-wide Expansions slice so pre-change runners register
	// non-ancestor expansion masks without needing a new wire field.
	ancestors := expansionAncestors(allExpansions, string(ref.NodeID))
	nodes, err := readNodeAndAncestorsTx(ctx, tx, t.team, ref, node, ancestors)
	if err != nil {
		return NodeStartupSnapshot{}, err
	}
	run.expansions = allExpansions

	if err := tx.Commit(); err != nil { //nolint:contextcheck // Commit uses the context captured by beginTx.
		return NodeStartupSnapshot{}, err
	}
	return NodeStartupSnapshot{
		Snapshot: RunSnapshot{
			Run:        run,
			Nodes:      nodes,
			Expansions: allExpansions,
			StoreNow:   now,
		},
		ArtifactSources: sources,
		RecoverySource:  recovery,
		Omitted:         omitted,
	}, nil
}

// safety: mirrors the route policy for GET /api/v1/runs/{run}/local-host/nodes/{job}/snapshot
// inside the same database snapshot as the read, using the snapshot's clock.
func (t *Tenant) authorizeNodeStartupTx(ctx context.Context, tx *storeTx, authority capability.AuthorityRef, ref runspec.NodeRef) (capability.Principal, *NodeStartupOmission, error) {
	chain, err := teamAuthorityChainTx(ctx, tx, t.team, authority, true, sameTeam)
	if err != nil {
		return capability.Principal{}, nil, err
	}
	p := chain[0].principal
	omission := chain[0].startupOmission
	c := p.Capability
	if p.Class != capability.CredentialBearer || c.Audience != capability.Controller || c.Delivery != capability.DeliveryDirect || c.Unit == "" {
		return capability.Principal{}, nil, bindingRefusal()
	}
	target := capability.Target{Team: string(t.team), RunID: string(ref.RunID), NodeID: string(ref.NodeID)}
	now := tx.now(ctx)

	switch c.Unit {
	case capability.UnitNode:
		if !slices.Contains(c.Grants, capability.DataRead) {
			return capability.Principal{}, nil, bindingRefusal()
		}
		if err := checkRelationTx(ctx, tx, p, capability.BindOwnNode, target); err != nil {
			return capability.Principal{}, nil, err
		}
		state, err := authenticationBindingTx(ctx, tx, c)
		if err != nil {
			return capability.Principal{}, nil, bindingRefusal()
		}
		// safety: mirror currentControllerAttempt for zero-bound node awards while keeping
		// explicitly wrong attempts refused.
		effective := c.Binding
		if effective.Kind == capability.BindingNode && effective.Expansion == nil &&
			effective.Attempt == 0 && state.Current.Attempt > 0 &&
			effective.RunID == state.Current.RunID &&
			effective.NodeID == state.Current.NodeID &&
			effective.Generation == state.Current.Generation &&
			effective.Holder == state.Current.Holder {
			effective.Attempt = state.Current.Attempt
		}
		if !sameStartupFence(effective, state.Current) || state.FinishedAt != nil || state.RunFinished || !now.Before(state.LeaseExpiresAt) {
			return capability.Principal{}, nil, bindingRefusal()
		}
		var livePrefix string
		if err := tx.QueryRowContext(ctx, `SELECT capability_prefix FROM nodes WHERE team=? AND run_id=? AND node_id=?`, t.team, ref.RunID, ref.NodeID).Scan(&livePrefix); err != nil || livePrefix == "" {
			return capability.Principal{}, nil, bindingRefusal()
		}
		if c.Issuance == capability.Award || c.Issuance == capability.Exchange {
			if c.Prefix != livePrefix {
				return capability.Principal{}, nil, bindingRefusal()
			}
		} else if !slices.ContainsFunc(chain, func(a authorityNode) bool { return a.principal.Capability.Prefix == livePrefix }) {
			return capability.Principal{}, nil, bindingRefusal()
		}
		return p, omission, nil
	case capability.UnitTrigger, capability.UnitPlan:
		if !slices.Contains(c.Grants, capability.DataRead) {
			return capability.Principal{}, nil, bindingRefusal()
		}
		if err := checkRelationTx(ctx, tx, p, capability.BindPlanOwner, target); err != nil {
			return capability.Principal{}, nil, err
		}
		state, err := authenticationBindingTx(ctx, tx, c)
		if err != nil {
			return capability.Principal{}, nil, bindingRefusal()
		}
		if c.Purpose == capability.PurposeHere && c.Binding.Generation == 0 {
			if state.RunFinished || !state.HereClaimed || state.FinishedAt != nil || !now.Before(state.LeaseExpiresAt) ||
				c.Binding.RunID == "" || c.Binding.RunID != state.Current.RunID ||
				c.Binding.Reservation != "here:"+c.Binding.RunID || c.Binding.Reservation != state.Current.Reservation {
				return capability.Principal{}, nil, bindingRefusal()
			}
			return p, nil, nil
		}
		if !sameStartupFence(c.Binding, state.Current) || state.FinishedAt != nil || state.RunFinished || !now.Before(state.LeaseExpiresAt) {
			return capability.Principal{}, nil, bindingRefusal()
		}
		return p, nil, nil
	case capability.UnitEval:
		if c.Purpose != capability.PurposeEval || !slices.Contains(c.Grants, capability.ExpansionSubmit) ||
			c.Binding.Expansion == nil || c.Binding.Expansion.Kind != capability.UnitEval || c.Binding.Expansion.ID != c.UnitID {
			return capability.Principal{}, nil, bindingRefusal()
		}
		if err := checkRelationTx(ctx, tx, p, capability.BindRun, target); err != nil {
			return capability.Principal{}, nil, err
		}
		state, err := authenticationBindingTx(ctx, tx, c)
		if err != nil {
			return capability.Principal{}, nil, bindingRefusal()
		}
		if !startupExpansionLive(c.Binding, state, now) {
			return capability.Principal{}, nil, bindingRefusal()
		}
		return p, nil, nil
	default:
		return capability.Principal{}, nil, bindingRefusal()
	}
}

func sameStartupFence(a, b capability.Binding) bool {
	return a.Kind == b.Kind && a.RunID != "" && a.RunID == b.RunID && a.NodeID == b.NodeID &&
		a.Generation > 0 && a.Generation == b.Generation && a.Holder != "" && a.Holder == b.Holder && a.Attempt == b.Attempt
}

func startupExpansionLive(b capability.Binding, state capability.BindingState, now time.Time) bool {
	expansion := state.Expansion
	if b.Expansion == nil || expansion == nil || expansion.Lease != *b.Expansion ||
		expansion.Lease.ID == "" || expansion.Lease.Holder == "" || expansion.Lease.Generation <= 0 ||
		state.RunCancelled || state.RunFinished || state.FinishedAt == nil && !(expansion.Lease.Kind == capability.UnitEval && expansion.ApprovalPredicate) ||
		b.RunID == "" || b.RunID != state.Current.RunID || b.NodeID == "" || b.NodeID != state.Current.NodeID ||
		b.Generation < 0 || b.Generation != state.Current.Generation || !now.Before(expansion.ExpiresAt) {
		return false
	}
	return expansion.Lease.Kind == capability.UnitEval || expansion.Lease.Kind == capability.UnitTrigger
}

func readNodeStartupRunTx(ctx context.Context, tx *storeTx, team Team, id string, trustedOmission *AcceptedDocumentsIdentity) (RunRow, *AcceptedDocumentsIdentity, error) {
	if trustedOmission != nil {
		run, omitted, ok, err := readNodeStartupRunOmittedTx(ctx, tx, team, id, *trustedOmission)
		if err != nil {
			return RunRow{}, nil, err
		}
		if ok {
			return run, omitted, nil
		}
	}
	run, err := readNodeStartupRunFullTx(ctx, tx, team, id)
	if err != nil {
		return RunRow{}, nil, err
	}
	return run, nil, nil
}

// perf: deliberately omits spec_json and plan_json from the SELECT list when the
// live direct award already carries a trusted server-only StartupOmission binding.
func readNodeStartupRunOmittedTx(ctx context.Context, tx *storeTx, team Team, id string, trusted AcceptedDocumentsIdentity) (RunRow, *AcceptedDocumentsIdentity, bool, error) {
	v := RunRow{Team: team, Execution: runstate.Execution{ID: id}}
	var request, lineage, actor []byte
	var requestHash, specHash, retryOf string
	var cancel, start, finish, sealedAt sql.NullInt64
	var created, acceptedGen int64
	var controller bool
	var execution executionLineage

	query := `SELECT number,pipeline,status,request_json,request_hash,spec_hash,sealed_at,plan_hash,plan_accepted_generation,` +
		`retry_of,lineage_json,dispatch,cancel_requested_at,cancel_reason,started_at,finished_at,state_seq,state_digest,state_actor,` +
		`created_at,` + controllerRunOwnership + ` ` +
		`FROM runs r WHERE team=? AND id=?`
	err := tx.QueryRowContext(ctx, query, team, id).Scan(
		&v.Number, &v.Pipeline, &v.State, &request, &requestHash, &specHash, &sealedAt, &v.PlanHash, &acceptedGen,
		&retryOf, &lineage, &v.Dispatch, &cancel, &v.CancelReason, &start, &finish, &v.StateSeq, &v.StateDigest, &actor, &created,
		&controller,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return v, nil, false, notFound("run", id)
	}
	if err != nil {
		return v, nil, false, err
	}
	if !sealedAt.Valid || cancel.Valid || finish.Valid ||
		acceptedGen != trusted.Generation ||
		requestHash != trusted.RequestHash ||
		specHash != trusted.SpecHash ||
		v.PlanHash != trusted.PlanHash {
		return RunRow{}, nil, false, nil
	}
	if len(request) > 0 {
		if err := decodeRunRequest(tx.store, team, id, request, &v.Request); err != nil {
			return v, nil, false, persistedRunError(err)
		}
	}
	for _, item := range []struct {
		raw []byte
		dst any
	}{{lineage, &execution}, {actor, &v.StateActor}} {
		if len(item.raw) > 0 {
			if err := json.Unmarshal(item.raw, item.dst); err != nil {
				return v, nil, false, persistedRunError(err)
			}
		}
	}
	if retryOf != execution.Lineage.RetryOf || string(v.Request.Hash) != trusted.RequestHash {
		return RunRow{}, nil, false, nil
	}
	v.Lineage, v.Retry = execution.Lineage, execution.Retry
	v.admission = execution.admissionIdentity
	v.CreatedAt = time.Unix(0, created).UTC()
	v.CancelRequestedAt, v.StartedAt, v.FinishedAt = stateTime(cancel), stateTime(start), stateTime(finish)
	if err := populateNodeStartupRunOwnerTx(ctx, tx, team, id, controller, &v); err != nil {
		return v, nil, false, err
	}
	idCopy := trusted
	return v, &idCopy, true, nil
}

func readNodeStartupRunFullTx(ctx context.Context, tx *storeTx, team Team, id string) (RunRow, error) {
	v := RunRow{Team: team, Execution: runstate.Execution{ID: id}}
	var request, spec, plan, lineage, actor []byte
	var cancel, start, finish sql.NullInt64
	var created int64
	var controller bool
	var execution executionLineage

	query := `SELECT number,pipeline,status,request_json,plan_hash,` +
		`lineage_json,dispatch,cancel_requested_at,cancel_reason,started_at,finished_at,state_seq,state_digest,state_actor,` +
		`created_at,` + controllerRunOwnership + `,spec_json,plan_json ` +
		`FROM runs r WHERE team=? AND id=?`
	err := tx.QueryRowContext(ctx, query, team, id).Scan(
		&v.Number, &v.Pipeline, &v.State, &request, &v.PlanHash,
		&lineage, &v.Dispatch, &cancel, &v.CancelReason, &start, &finish, &v.StateSeq, &v.StateDigest, &actor, &created,
		&controller, &spec, &plan,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return v, notFound("run", id)
	}
	if err != nil {
		return v, err
	}
	if len(request) > 0 {
		if err := decodeRunRequest(tx.store, team, id, request, &v.Request); err != nil {
			return v, persistedRunError(err)
		}
	}
	if len(spec) > 0 && string(spec) != "null" {
		v.Spec = new(runspec.Spec)
		if err := decodeRunSpec(tx.store, team, id, spec, v.Spec); err != nil {
			return v, persistedRunError(err)
		}
	}
	v.Plan, err = decodeArgumentBody(tx.store, team, id, planArgumentsScope, plan)
	if err != nil {
		return v, err
	}
	for _, item := range []struct {
		raw []byte
		dst any
	}{{lineage, &execution}, {actor, &v.StateActor}} {
		if len(item.raw) > 0 {
			if err := json.Unmarshal(item.raw, item.dst); err != nil {
				return v, persistedRunError(err)
			}
		}
	}
	v.Lineage, v.Retry = execution.Lineage, execution.Retry
	v.admission = execution.admissionIdentity
	v.CreatedAt = time.Unix(0, created).UTC()
	v.CancelRequestedAt, v.StartedAt, v.FinishedAt = stateTime(cancel), stateTime(start), stateTime(finish)
	if err := populateNodeStartupRunOwnerTx(ctx, tx, team, id, controller, &v); err != nil {
		return v, err
	}
	return v, nil
}

func populateNodeStartupRunOwnerTx(ctx context.Context, tx *storeTx, team Team, id string, controller bool, v *RunRow) error {
	if v.Request.Request.Mode == runspec.IntakePublish {
		return nil
	}
	if controller {
		owner := controllerActor(id).Owner
		v.Owner = &owner
		return nil
	}
	owner := runstate.OwnerLeaseRef{Kind: runstate.OwnerTrigger, EvalFence: runspec.EvalFence{RunID: runspec.RunID(id)}}
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(claimed_by,''),generation FROM triggers WHERE team=? AND id=?`, team, id).Scan(&owner.Holder, &owner.Generation)
	if err == nil {
		v.Owner = &owner
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

// safety: send-once eligibility is evaluated once during direct UnitNode award/exchange
// issuance; ineligible, legacy, protected, or rotation-envelopable rows return (nil, nil)
// so issuance proceeds normally and later startup reads return full snapshots.
func evaluateNodeStartupOmissionTx(ctx context.Context, tx *storeTx, c capability.Capability) (*NodeStartupOmission, error) {
	team := Team(c.Team)
	id := c.Binding.RunID
	if team == "" || id == "" || c.Binding.NodeID == "" || c.Binding.Generation <= 0 || c.Binding.Attempt < 0 {
		return nil, nil
	}
	var requestRaw, specRaw, planRaw, lineageRaw []byte
	var requestHash, specHash, planHash, retryOf string
	var sealedAt, cancel, finish sql.NullInt64
	var acceptedGen int64
	err := tx.QueryRowContext(ctx,
		`SELECT request_json,request_hash,spec_json,spec_hash,sealed_at,plan_json,plan_hash,plan_accepted_generation,retry_of,lineage_json,cancel_requested_at,finished_at FROM runs WHERE team=? AND id=?`,
		team, id,
	).Scan(&requestRaw, &requestHash, &specRaw, &specHash, &sealedAt, &planRaw, &planHash, &acceptedGen, &retryOf, &lineageRaw, &cancel, &finish)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !sealedAt.Valid || acceptedGen <= 0 || cancel.Valid || finish.Valid ||
		requestHash == "" || specHash == "" || planHash == "" ||
		len(requestRaw) == 0 || len(specRaw) == 0 || string(specRaw) == "null" ||
		len(planRaw) == 0 || string(planRaw) == "null" {
		return nil, nil
	}
	if !lineageRetryOfMatches(lineageRaw, retryOf) {
		return nil, nil
	}
	if !rawDocumentsEligibleForOmission(team, id, retryOf, requestRaw, specRaw, planRaw, requestHash, specHash, planHash) {
		return nil, nil
	}
	omission := &NodeStartupOmission{
		Team:       team,
		RunID:      id,
		NodeID:     c.Binding.NodeID,
		Generation: c.Binding.Generation,
		Attempt:    c.Binding.Attempt,
		Identity: AcceptedDocumentsIdentity{
			RunID:       id,
			RequestHash: requestHash,
			SpecHash:    specHash,
			PlanHash:    planHash,
			Generation:  acceptedGen,
		},
	}
	if !validNodeStartupOmission(c, *omission) {
		return nil, nil
	}
	return omission, nil
}

type omissionSpecHeader struct {
	Version  int                   `json:"version"`
	Request  runspec.SealedRequest `json:"request"`
	Resolved struct {
		Args                 map[string]string              `json:"args"`
		SecretArgs           []string                       `json:"secret_args"`
		ArgumentDeclarations []nodewire.ArgumentDescription `json:"argument_declarations"`
		SecretRegistration   runspec.SecretRegistration     `json:"secret_registration"`
	} `json:"resolved"`
	PlanHash runspec.Hash `json:"plan_hash"`
	Hash     runspec.Hash `json:"hash"`
}

type omissionPlanArguments struct {
	Arguments []struct {
		Secret  bool    `json:"secret"`
		Default *string `json:"default"`
	} `json:"arguments"`
}

type omissionPlanHeader struct {
	omissionPlanArguments
	Jobs []omissionPlanArguments `json:"jobs"`
}

func lineageRetryOfMatches(raw []byte, retryOf string) bool {
	var execution executionLineage
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &execution); err != nil {
			return false
		}
	}
	return retryOf == execution.Lineage.RetryOf
}

func mapHasNonEmptyValue(values map[string]string) bool {
	for _, v := range values {
		if v != "" {
			return true
		}
	}
	return false
}

// safety: checks award-time eligibility against legacy rows (including positive
// plan_accepted_generation), protected arguments, stored sealed_arguments envelopes,
// and plaintext cases that RotateSealedValues would envelope (public args/defaults),
// without re-running omission-only canonical rehashing on trusted acceptance output.
func rawDocumentsEligibleForOmission(team Team, runID, retryOf string, requestRaw, specRaw, planRaw []byte, requestHash, specHash, planHash string) bool {
	if len(requestRaw) == 0 || len(specRaw) == 0 || len(planRaw) == 0 ||
		requestHash == "" || specHash == "" || planHash == "" {
		return false
	}
	if env, err := sealedArgumentsEnvelope(requestRaw); err != nil || env != "" {
		return false
	}
	if env, err := sealedArgumentsEnvelope(specRaw); err != nil || env != "" {
		return false
	}
	if env, err := bodyArgumentsEnvelope(planRaw); err != nil || env != "" {
		return false
	}
	var req runspec.SealedRequest
	if json.Unmarshal(requestRaw, &req) != nil {
		return false
	}
	if !decodedRequestEligibleForOmission(team, runID, retryOf, req, requestHash) {
		return false
	}
	var spec omissionSpecHeader
	if json.Unmarshal(specRaw, &spec) != nil {
		return false
	}
	if spec.Version != 1 ||
		spec.Resolved.SecretRegistration.Version != 1 ||
		string(spec.Hash) != specHash ||
		string(spec.PlanHash) != planHash ||
		string(spec.Request.Hash) != requestHash ||
		spec.Request.Version != 1 ||
		spec.Request.Request.Team != string(team) ||
		spec.Request.RunID != req.RunID ||
		len(spec.Resolved.SecretArgs) > 0 ||
		len(spec.Resolved.SecretRegistration.Values) > 0 ||
		len(spec.Resolved.SecretRegistration.Defaults) > 0 ||
		len(spec.Resolved.SecretRegistration.ListArgs) > 0 ||
		mapHasNonEmptyValue(spec.Request.Request.RequestedArgs) ||
		mapHasNonEmptyValue(spec.Resolved.Args) {
		return false
	}
	for _, decl := range spec.Resolved.ArgumentDeclarations {
		if decl.Secret || (decl.Default != nil && *decl.Default != "") {
			return false
		}
	}
	var plan omissionPlanHeader
	if json.Unmarshal(planRaw, &plan) != nil || plan.Jobs == nil {
		return false
	}
	for _, arg := range plan.Arguments {
		if arg.Secret || (arg.Default != nil && *arg.Default != "") {
			return false
		}
	}
	for _, job := range plan.Jobs {
		for _, arg := range job.Arguments {
			if arg.Secret || (arg.Default != nil && *arg.Default != "") {
				return false
			}
		}
	}
	return true
}

func decodedRequestEligibleForOmission(team Team, runID, retryOf string, request runspec.SealedRequest, requestHash string) bool {
	if request.Version != 1 || requestHash == "" || string(request.Hash) != requestHash {
		return false
	}
	if request.Request.Team != string(team) || request.RunID == "" {
		return false
	}
	if retryOf == "" && request.RunID != runID {
		return false
	}
	if len(request.Request.SecretArgs.Value) > 0 {
		return false
	}
	if !request.Request.SecretArgs.Set && len(request.Request.RequestedArgs) > 0 {
		return false
	}
	if mapHasNonEmptyValue(request.Request.RequestedArgs) {
		return false
	}
	return true
}

func readNodeRecoverySourceTx(ctx context.Context, tx *storeTx, team Team, runID runspec.RunID, onFailureOf string) (*runstate.NodeRow, error) {
	if onFailureOf == "" {
		return nil, nil
	}
	var status runstate.NodeStatus
	var outcome runstate.NodeState
	var generation runspec.ClaimGeneration
	err := tx.QueryRowContext(ctx, `SELECT status,outcome,generation FROM nodes WHERE team=? AND run_id=? AND node_id=?`, team, runID, onFailureOf).Scan(&status, &outcome, &generation)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &runstate.NodeRow{
		Ref:        runspec.NodeRef{RunID: runID, NodeID: runspec.NodeID(onFailureOf)},
		Status:     status,
		Outcome:    outcome,
		Generation: generation,
	}, nil
}

func readNodeArtifactSourcesTx(ctx context.Context, tx *storeTx, team Team, ref runspec.NodeRef, consumes []nodewire.ArtifactInput) (_ map[string]blob.RecordKey, err error) {
	sources := map[string]blob.RecordKey{}
	if len(consumes) == 0 {
		return sources, nil
	}
	producers := make([]string, 0, len(consumes))
	seen := make(map[string]bool, len(consumes))
	for _, edge := range consumes {
		if edge.Producer == "" || runspec.NodeID(edge.Producer) == ref.NodeID || seen[edge.Producer] {
			continue
		}
		seen[edge.Producer] = true
		producers = append(producers, edge.Producer)
	}
	if len(producers) == 0 {
		return sources, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(producers)), ",")
	args := make([]any, 0, 2+len(producers))
	args = append(args, team, ref.RunID)
	for _, p := range producers {
		args = append(args, p)
	}
	rows, err := tx.queryContext(ctx, `SELECT node_id,manifest_record FROM nodes WHERE team=? AND run_id=? AND status='done' AND manifest_record IS NOT NULL AND node_id IN (`+placeholders+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer closeRowsInto(rows, &err)
	for rows.Next() {
		var producer string
		var raw []byte
		if err := rows.Scan(&producer, &raw); err != nil {
			return nil, err
		}
		if len(raw) == 0 {
			continue
		}
		var key blob.RecordKey
		if err := json.Unmarshal(raw, &key); err != nil {
			return nil, persistedRunError(err)
		}
		sources[producer] = key
	}
	return sources, rows.Err()
}

func expansionAncestors(expansions []runstate.AcceptedExpansionRow, nodeID string) map[string]bool {
	if len(expansions) == 0 {
		return nil
	}
	parents := make(map[string]string, len(expansions))
	for _, expansion := range expansions {
		var plan nodewire.PlanDoc
		if json.Unmarshal(expansion.Body, &plan) != nil {
			continue
		}
		for _, job := range plan.Jobs {
			parents[job.ID] = string(expansion.Source.NodeID)
		}
	}
	ancestors := map[string]bool{}
	for parent, ok := parents[nodeID]; ok && !ancestors[parent]; parent, ok = parents[parent] {
		ancestors[parent] = true
	}
	if len(ancestors) == 0 {
		return nil
	}
	return ancestors
}

func readNodeAndAncestorsTx(ctx context.Context, tx *storeTx, team Team, ref runspec.NodeRef, node runstate.NodeRow, ancestors map[string]bool) (_ []runstate.NodeRow, err error) {
	if len(ancestors) == 0 {
		return []runstate.NodeRow{node}, nil
	}
	ids := make([]string, 0, len(ancestors)+1)
	ids = append(ids, string(ref.NodeID))
	for id := range ancestors {
		if id != string(ref.NodeID) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, 0, 2+len(ids))
	args = append(args, team, ref.RunID)
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := tx.queryContext(ctx, `SELECT `+nodeReadColumns+` FROM nodes WHERE team=? AND run_id=? AND node_id IN (`+placeholders+`) ORDER BY seq,node_id`, args...)
	if err != nil {
		return nil, err
	}
	defer closeRowsInto(rows, &err)
	out := make([]runstate.NodeRow, 0, len(ids))
	for rows.Next() {
		row, err := scanNode(tx.store, team, rows, ref.RunID)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}
