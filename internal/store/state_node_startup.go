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

// AcceptedDocumentsIdentity names the stored seals and acceptance generation
// for a run's accepted documents.
type AcceptedDocumentsIdentity struct {
	RequestHash string
	SpecHash    string
	PlanHash    string
	Generation  int64
}

// Valid reports whether all seals are non-empty and Generation is positive.
func (id AcceptedDocumentsIdentity) Valid() bool {
	return id.RequestHash != "" && id.SpecHash != "" && id.PlanHash != "" && id.Generation > 0
}

// NodeStartupSnapshot carries one authorized, single-snapshot read of a job's
// live startup facts, its declared recovery and artifact selectors, and its
// generator ancestry. When Omitted is non-nil, Snapshot.Run.Spec and
// Snapshot.Run.Plan were intentionally omitted because the stored identity
// matched the caller's held hint.
type NodeStartupSnapshot struct {
	Snapshot           RunSnapshot
	ArtifactSources    map[string]blob.RecordKey
	RecoverySource     *runstate.NodeRow
	Omitted            *AcceptedDocumentsIdentity
	AcceptedGeneration int64
}

// ReadNodeStartup authorizes the caller and reads the target job's live facts
// in a single database snapshot transaction. When held matches a verified,
// non-protected, active acceptance for a direct node award, Spec and Plan are
// omitted and Omitted names the exact stored identity.
func (t *Tenant) ReadNodeStartup(ctx context.Context, authority capability.AuthorityRef, ref runspec.NodeRef, held *AcceptedDocumentsIdentity) (result NodeStartupSnapshot, err error) {
	defer func() { err = snapshotReadError(ctx, err) }()
	tx, err := t.s.beginSnapshotReadTx(ctx)
	if err != nil {
		return NodeStartupSnapshot{}, err
	}
	defer rollbackOrLog(tx) //nolint:contextcheck // Rollback uses the context captured by beginTx.

	principal, err := t.authorizeNodeStartupTx(ctx, tx, authority, ref)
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

	// safety: only direct/exchanged UnitNode awards on an active job may omit documents.
	c := principal.Capability
	mayOmit := c.Unit == capability.UnitNode &&
		c.Delivery == capability.DeliveryDirect &&
		(c.Issuance == capability.Award || c.Issuance == capability.Exchange) &&
		node.CancelRequestedAt == nil &&
		node.FinishedAt == nil

	var wantHeld *AcceptedDocumentsIdentity
	if mayOmit && held != nil && held.Valid() {
		wantHeld = held
	}

	run, omitted, acceptedGen, err := readNodeStartupRunTx(ctx, tx, t.team, string(ref.RunID), wantHeld, mayOmit)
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
	ancestors, ancestryExpansions, maskRegistrations := projectNodeExpansions(allExpansions, string(ref.NodeID))
	nodes, err := readNodeAndAncestorsTx(ctx, tx, t.team, ref, node, ancestors)
	if err != nil {
		return NodeStartupSnapshot{}, err
	}
	run.expansions = ancestryExpansions

	if err := tx.Commit(); err != nil { //nolint:contextcheck // Commit uses the context captured by beginTx.
		return NodeStartupSnapshot{}, err
	}
	return NodeStartupSnapshot{
		Snapshot: RunSnapshot{
			Run:               run,
			Nodes:             nodes,
			Expansions:        ancestryExpansions,
			MaskRegistrations: maskRegistrations,
			StoreNow:          now,
		},
		ArtifactSources:    sources,
		RecoverySource:     recovery,
		Omitted:            omitted,
		AcceptedGeneration: acceptedGen,
	}, nil
}

// safety: mirrors the route policy for GET /api/v1/runs/{run}/local-host/nodes/{job}/snapshot
// inside the same database snapshot as the read, using the snapshot's clock.
func (t *Tenant) authorizeNodeStartupTx(ctx context.Context, tx *storeTx, authority capability.AuthorityRef, ref runspec.NodeRef) (capability.Principal, error) {
	chain, err := teamAuthorityChainTx(ctx, tx, t.team, authority, true, sameTeam)
	if err != nil {
		return capability.Principal{}, err
	}
	p := chain[0].principal
	c := p.Capability
	if p.Class != capability.CredentialBearer || c.Audience != capability.Controller || c.Delivery != capability.DeliveryDirect || c.Unit == "" {
		return capability.Principal{}, bindingRefusal()
	}
	target := capability.Target{Team: string(t.team), RunID: string(ref.RunID), NodeID: string(ref.NodeID)}
	now := tx.now(ctx)

	switch c.Unit {
	case capability.UnitNode:
		if !slices.Contains(c.Grants, capability.DataRead) {
			return capability.Principal{}, bindingRefusal()
		}
		if err := checkRelationTx(ctx, tx, p, capability.BindOwnNode, target); err != nil {
			return capability.Principal{}, err
		}
		state, err := authenticationBindingTx(ctx, tx, c)
		if err != nil {
			return capability.Principal{}, bindingRefusal()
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
			return capability.Principal{}, bindingRefusal()
		}
		var livePrefix string
		if err := tx.QueryRowContext(ctx, `SELECT capability_prefix FROM nodes WHERE team=? AND run_id=? AND node_id=?`, t.team, ref.RunID, ref.NodeID).Scan(&livePrefix); err != nil || livePrefix == "" {
			return capability.Principal{}, bindingRefusal()
		}
		if c.Issuance == capability.Award || c.Issuance == capability.Exchange {
			if c.Prefix != livePrefix {
				return capability.Principal{}, bindingRefusal()
			}
		} else if !slices.ContainsFunc(chain, func(a authorityNode) bool { return a.principal.Capability.Prefix == livePrefix }) {
			return capability.Principal{}, bindingRefusal()
		}
		return p, nil
	case capability.UnitTrigger, capability.UnitPlan:
		if !slices.Contains(c.Grants, capability.DataRead) {
			return capability.Principal{}, bindingRefusal()
		}
		if err := checkRelationTx(ctx, tx, p, capability.BindPlanOwner, target); err != nil {
			return capability.Principal{}, err
		}
		state, err := authenticationBindingTx(ctx, tx, c)
		if err != nil {
			return capability.Principal{}, bindingRefusal()
		}
		if c.Purpose == capability.PurposeHere && c.Binding.Generation == 0 {
			if state.RunFinished || !state.HereClaimed || state.FinishedAt != nil || !now.Before(state.LeaseExpiresAt) ||
				c.Binding.RunID == "" || c.Binding.RunID != state.Current.RunID ||
				c.Binding.Reservation != "here:"+c.Binding.RunID || c.Binding.Reservation != state.Current.Reservation {
				return capability.Principal{}, bindingRefusal()
			}
			return p, nil
		}
		if !sameStartupFence(c.Binding, state.Current) || state.FinishedAt != nil || state.RunFinished || !now.Before(state.LeaseExpiresAt) {
			return capability.Principal{}, bindingRefusal()
		}
		return p, nil
	case capability.UnitEval:
		if c.Purpose != capability.PurposeEval || !slices.Contains(c.Grants, capability.ExpansionSubmit) ||
			c.Binding.Expansion == nil || c.Binding.Expansion.Kind != capability.UnitEval || c.Binding.Expansion.ID != c.UnitID {
			return capability.Principal{}, bindingRefusal()
		}
		if err := checkRelationTx(ctx, tx, p, capability.BindRun, target); err != nil {
			return capability.Principal{}, err
		}
		state, err := authenticationBindingTx(ctx, tx, c)
		if err != nil {
			return capability.Principal{}, bindingRefusal()
		}
		if !startupExpansionLive(c.Binding, state, now) {
			return capability.Principal{}, bindingRefusal()
		}
		return p, nil
	default:
		return capability.Principal{}, bindingRefusal()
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

// safety: nil in production; unit tests hook it to prove omission-only eligibility is skipped
// when omission is disabled or no usable held stamp matches the stored stamp columns.
var onNodeStartupOmissionCheck func()

func readNodeStartupRunTx(ctx context.Context, tx *storeTx, team Team, id string, held *AcceptedDocumentsIdentity, mayOmit bool) (RunRow, *AcceptedDocumentsIdentity, int64, error) {
	v := RunRow{Team: team, Execution: runstate.Execution{ID: id}}
	var request, spec, plan, lineage, actor []byte
	var requestHash, specHash, retryOf string
	var cancel, start, finish, sealedAt sql.NullInt64
	var created, acceptedGen int64
	var controller bool
	var execution executionLineage

	query := `SELECT number,pipeline,status,request_json,request_hash,spec_hash,sealed_at,plan_hash,plan_accepted_generation,` +
		`retry_of,lineage_json,dispatch,cancel_requested_at,cancel_reason,started_at,finished_at,state_seq,state_digest,state_actor,` +
		`created_at,` + controllerRunOwnership + `,spec_json,plan_json ` +
		`FROM runs r WHERE team=? AND id=?`
	err := tx.QueryRowContext(ctx, query, team, id).Scan(
		&v.Number, &v.Pipeline, &v.State, &request, &requestHash, &specHash, &sealedAt, &v.PlanHash, &acceptedGen,
		&retryOf, &lineage, &v.Dispatch, &cancel, &v.CancelReason, &start, &finish, &v.StateSeq, &v.StateDigest, &actor, &created,
		&controller, &spec, &plan,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return v, nil, 0, notFound("run", id)
	}
	if err != nil {
		return v, nil, 0, err
	}
	if len(request) > 0 {
		if err := decodeRunRequest(tx.store, team, id, request, &v.Request); err != nil {
			return v, nil, 0, persistedRunError(err)
		}
	}
	if len(spec) > 0 && string(spec) != "null" {
		v.Spec = new(runspec.Spec)
		if err := decodeRunSpec(tx.store, team, id, spec, v.Spec); err != nil {
			return v, nil, 0, persistedRunError(err)
		}
	}
	v.Plan, err = decodeArgumentBody(tx.store, team, id, planArgumentsScope, plan)
	if err != nil {
		return v, nil, 0, err
	}
	for _, item := range []struct {
		raw []byte
		dst any
	}{{lineage, &execution}, {actor, &v.StateActor}} {
		if len(item.raw) > 0 {
			if err := json.Unmarshal(item.raw, item.dst); err != nil {
				return v, nil, 0, persistedRunError(err)
			}
		}
	}
	v.Lineage, v.Retry = execution.Lineage, execution.Retry
	v.admission = execution.admissionIdentity
	v.CreatedAt = time.Unix(0, created).UTC()
	v.CancelRequestedAt, v.StartedAt, v.FinishedAt = stateTime(cancel), stateTime(start), stateTime(finish)

	// safety: skip omission-only eligibility unless a usable held stamp matches the stored
	// stamp columns; then strictly validate the exact raw bytes and seals before omitting.
	stampMatches := held != nil && held.Valid() &&
		requestHash == held.RequestHash &&
		specHash == held.SpecHash &&
		v.PlanHash == held.PlanHash &&
		acceptedGen == held.Generation

	var omitted *AcceptedDocumentsIdentity
	var advertisedGen int64
	if mayOmit && stampMatches && sealedAt.Valid && acceptedGen > 0 && !cancel.Valid && !finish.Valid &&
		retryOf == v.Lineage.RetryOf {
		if onNodeStartupOmissionCheck != nil {
			onNodeStartupOmissionCheck()
		}
		if requestEligibleForOmission(team, id, retryOf, request, v.Request, requestHash) &&
			specAndPlanEligibleForOmission(team, v.Request.RunID, spec, plan, v.Spec, requestHash, specHash, v.PlanHash) {
			v.Spec = nil
			v.Plan = nil
			idCopy := AcceptedDocumentsIdentity{
				RequestHash: requestHash,
				SpecHash:    specHash,
				PlanHash:    v.PlanHash,
				Generation:  acceptedGen,
			}
			omitted = &idCopy
			advertisedGen = acceptedGen
		}
	}

	if v.Request.Request.Mode != runspec.IntakePublish {
		if controller {
			owner := controllerActor(id).Owner
			v.Owner = &owner
		} else {
			owner := runstate.OwnerLeaseRef{Kind: runstate.OwnerTrigger, EvalFence: runspec.EvalFence{RunID: runspec.RunID(id)}}
			err = tx.QueryRowContext(ctx, `SELECT COALESCE(claimed_by,''),generation FROM triggers WHERE team=? AND id=?`, team, id).Scan(&owner.Holder, &owner.Generation)
			if err == nil {
				v.Owner = &owner
			} else if !errors.Is(err, sql.ErrNoRows) {
				return v, nil, 0, err
			}
		}
	}
	return v, omitted, advertisedGen, nil
}

func requestEligibleForOmission(team Team, runID, retryOf string, raw []byte, request runspec.SealedRequest, requestHash string) bool {
	if len(raw) == 0 || requestHash == "" || string(request.Hash) != requestHash {
		return false
	}
	if envelope, err := sealedArgumentsEnvelope(raw); err != nil || envelope != "" {
		return false
	}
	if err := runspec.VerifyRawRequest(raw, request); err != nil {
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
	return true
}

func specAndPlanEligibleForOmission(team Team, originRunID string, specRaw, planRaw []byte, spec *runspec.Spec, requestHash, specHash, planHash string) bool {
	if spec == nil || len(specRaw) == 0 || len(planRaw) == 0 || originRunID == "" || requestHash == "" || specHash == "" || planHash == "" {
		return false
	}
	if envelope, err := sealedArgumentsEnvelope(specRaw); err != nil || envelope != "" {
		return false
	}
	if envelope, err := bodyArgumentsEnvelope(planRaw); err != nil || envelope != "" {
		return false
	}
	if err := runspec.VerifyRawSpec(specRaw, *spec); err != nil {
		return false
	}
	if string(spec.Hash) != specHash || string(spec.PlanHash) != planHash ||
		string(spec.Request.Hash) != requestHash || spec.Request.Request.Team != string(team) ||
		spec.Request.RunID != originRunID {
		return false
	}
	if len(spec.Resolved.SecretArgs) > 0 ||
		len(spec.Resolved.SecretRegistration.Values) > 0 ||
		len(spec.Resolved.SecretRegistration.Defaults) > 0 ||
		len(spec.Resolved.SecretRegistration.ListArgs) > 0 {
		return false
	}
	for _, decl := range spec.Resolved.ArgumentDeclarations {
		if decl.Secret {
			return false
		}
	}
	if err := runspec.VerifyRawPlan(planRaw, runspec.Hash(planHash)); err != nil {
		return false
	}
	var plan nodewire.PlanDoc
	if err := json.Unmarshal(planRaw, &plan); err != nil || plan.Jobs == nil {
		return false
	}
	for _, job := range plan.Jobs {
		for _, arg := range job.Arguments {
			if arg.Secret {
				return false
			}
		}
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

func projectNodeExpansions(expansions []runstate.AcceptedExpansionRow, nodeID string) (map[string]bool, []runstate.AcceptedExpansionRow, []runspec.SecretRegistration) {
	if len(expansions) == 0 {
		return nil, nil, nil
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
	var filtered []runstate.AcceptedExpansionRow
	var masks []runspec.SecretRegistration
	for _, expansion := range expansions {
		if ancestors[string(expansion.Source.NodeID)] {
			filtered = append(filtered, expansion)
			continue
		}
		if len(expansion.Registration.Values) > 0 {
			masks = append(masks, runspec.SecretRegistration{
				Version: expansion.Registration.Version,
				Values:  slices.Clone(expansion.Registration.Values),
			})
		}
	}
	if len(ancestors) == 0 {
		ancestors = nil
	}
	return ancestors, filtered, masks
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
