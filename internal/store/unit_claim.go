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
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/pkg/match"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func (o *Operator) claimUnit(ctx context.Context, demand UnitDemand) (UnitClaim, error) {
	var out UnitClaim
	candidate := claimHead{}
	var err error
	var capacityMiss error
	if demand.Target != nil {
		candidate.Unit = *demand.Target
	} else {
		candidate, err = o.searchClaimUnit(ctx, demand)
		if err != nil {
			return UnitClaim{}, err
		}
	}
	err = o.s.inBlobTx(ctx, func(tx *storeTx) error {
		out = UnitClaim{}
		capacityMiss = nil
		if err := lockClaimQueueTx(ctx, tx); err != nil {
			return err
		}
		claimant := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: demand.CapabilityPrefix}
		if err := tx.operator.lockAuthorityTx(ctx, tx, []capability.AuthorityRef{claimant}); err != nil {
			return err
		}
		if demand.FreeSlots != nil && *demand.FreeSlots <= 0 {
			return notFound("eligible work", "")
		}
		out, err = tx.operator.claimUnitTx(ctx, tx, demand, candidate)
		if errors.Is(err, errClaimCapacityUnavailable) {
			capacityMiss = err
			return nil
		}
		return err
	})
	if err == nil {
		err = capacityMiss
	}
	if err == errRankingHold && demand.Target == nil {
		err = notFound("eligible work", "")
	}
	if err != nil {
		var unpriced *UnpricedCPUClassError
		if errors.As(err, &unpriced) && unpriced.RunID != "" && unpriced.NodeID != "" {
			err = errors.Join(err, o.failUnpricedClaim(ctx, demand, unpriced))
		}
		var expired *JobDurationLimitError
		if errors.As(err, &expired) {
			if failed := o.failExpiredClaim(ctx, demand, expired); failed != nil {
				err = errors.Join(err, failed)
			} else {
				err = notFound("eligible work", "")
			}
		}
		return UnitClaim{}, err
	}
	return out, nil
}

// safety: close the search snapshot before rechecking timed waits under writer fences.
func (o *Operator) searchClaimUnit(ctx context.Context, demand UnitDemand) (claimHead, error) {
	tx, err := o.s.beginSnapshotReadTx(ctx)
	if err != nil {
		return claimHead{}, err
	}
	defer rollbackOrLog(tx)
	wake := claimWakeFrom(ctx)
	if wake != nil {
		wake.searched = tx.now(ctx)
		wake.sampled = time.Now()
		wake.until = wake.searched.Add(demand.WakeFor)
	}
	p, err := tx.ResolveAuthority(ctx, capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: demand.CapabilityPrefix})
	if err != nil {
		return claimHead{}, err
	}
	kinds, err := claimKinds(p.Capability, demand)
	if err != nil {
		return claimHead{}, err
	}
	if demand.FreeSlots != nil && *demand.FreeSlots <= 0 {
		return claimHead{}, notFound("eligible work", "")
	}
	current, err := claimFactsTx(ctx, tx, demand)
	if err != nil {
		return claimHead{}, err
	}
	// perf: bound claimants already look up their one run directly, and the Cloud
	// launcher checks every team's queue at once when it gathers team facts.
	if current.Cloud == 0 && current.BindRun == "" && len(current.Pushes) == 0 {
		queued, err := claimableUnitQueuedTx(ctx, tx, current.Team, kinds)
		if err != nil {
			return claimHead{}, err
		}
		if !queued {
			return claimHead{}, notFound("eligible work", "")
		}
	}
	q := claimSQL{}
	if err := claimInputsForTx(ctx, tx, demand, kinds, current, &q); err != nil {
		return claimHead{}, err
	}
	tx.groupWaits = make(map[UnitRef]groupWaitObservation)
	tx.claimCapacity = &claimCapacitySearch{accounting: make(map[claimCapacityKey]concurrencyAccounting), blocked: []claimBlockedGroup{}}
	q.capacity = tx.claimCapacity
	head, searchErr := searchClaimTx(ctx, tx, demand, &q)
	if wake != nil && errors.Is(searchErr, ErrNotFound) {
		if err := nextClaimQueueDeadlineTx(ctx, tx, &q, demand, wake.until); err != nil {
			return claimHead{}, err
		}
	}
	if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
		return claimHead{}, err
	}
	for unit, observed := range tx.groupWaits {
		if err := o.recordObservedGroupWait(ctx, demand, unit, observed); err != nil {
			return claimHead{}, err
		}
	}
	return head, searchErr
}

var errRankingHold = authorityError(hosterr.LockHeld, "work is waiting for a preferred runner")

func claimKinds(c capability.Capability, demand UnitDemand) ([]capability.UnitKind, error) {
	if c.Audience != capability.Controller || c.Subject.ID == "" {
		return nil, authorityError(hosterr.Forbidden, "claim requires controller authority")
	}
	kinds := slices.Clone(demand.Kinds)
	if demand.Target != nil && len(kinds) == 0 {
		kinds = []capability.UnitKind{demand.Target.Kind}
	}
	if len(kinds) == 0 {
		return nil, authorityError(apierr.BadRequest, "claim requires unit kinds")
	}
	seen := map[capability.UnitKind]bool{}
	for _, kind := range kinds {
		if !slices.Contains([]capability.UnitKind{capability.UnitTrigger, capability.UnitNode, capability.UnitPlan, capability.UnitEval}, kind) || seen[kind] {
			return nil, authorityError(apierr.BadRequest, "claim kinds must be known and unique")
		}
		seen[kind] = true
	}
	if demand.Target != nil && !seen[demand.Target.Kind] {
		return nil, authorityError(apierr.BadRequest, "claim target is outside requested kinds")
	}
	for _, kind := range kinds {
		grant := capability.NodesClaim
		if kind == capability.UnitTrigger || kind == capability.UnitPlan {
			grant = capability.TriggersClaim
		}
		unbound := c.Binding.Kind == capability.BindingNone || c.Binding.Kind == capability.BindingPush
		allowed := slices.Contains(c.Grants, grant) && (kind == capability.UnitNode || kind == capability.UnitTrigger || unbound)
		if launcherClaimant(c) {
			allowed = kind == capability.UnitPlan || kind == capability.UnitEval || kind == capability.UnitNode
		}
		if c.Purpose == capability.PurposeHere {
			allowed = kind == capability.UnitTrigger && demand.Target != nil && string(demand.Target.RunID) == c.Binding.RunID && slices.Contains(c.Grants, capability.TriggerHost)
		}
		if !allowed {
			return nil, authorityError(hosterr.Forbidden, "claimant lacks the unit claim grant")
		}
	}
	return kinds, nil
}

func (op *Operator) claimUnitTx(ctx context.Context, tx *storeTx, demand UnitDemand, candidate claimHead) (_ UnitClaim, err error) {
	unit := candidate.Unit
	defer func() {
		var unpriced *UnpricedCPUClassError
		if errors.As(err, &unpriced) {
			unpriced.RunID, unpriced.NodeID = string(unit.RunID), string(unit.NodeID)
		}
	}()

	prepared, err := op.prepareUnitClaimTx(ctx, tx, demand, candidate)
	if err != nil {
		return UnitClaim{}, err
	}
	if !prepared.ready {
		if err := recordGroupWaitTx(ctx, tx, prepared.team, unit, groupWaitObservation{}); err != nil {
			return UnitClaim{}, err
		}
		return UnitClaim{}, errClaimCapacityUnavailable
	}
	p, team, profile, requirements := prepared.principal, prepared.team, prepared.profile, prepared.requirements
	policy, _ := claimPlacementFromContext(ctx)
	placement := placementNone
	if unit.Kind == capability.UnitNode {
		var body []byte
		if err := tx.QueryRowContext(ctx, `SELECT execution_json FROM nodes WHERE team=? AND run_id=? AND node_id=?`, team, unit.RunID, unit.NodeID).Scan(&body); err != nil {
			return UnitClaim{}, err
		}
		var execution runspec.JobExecutionSettings
		if err := json.Unmarshal(body, &execution); err != nil {
			return UnitClaim{}, err
		}
		preferences := policy.preferencesFor(execution.Prefers.Value)
		if len(preferences) > 0 && len(preferences[0].Prefers) > 0 {
			placement = placementFallback
			if placementRank(profile, requirements, preferences) == 0 {
				placement = placementPreferred
			}
		}
	}
	if err := consumeClaimSlotTx(ctx, tx, demand.CapabilityPrefix, p.Capability.Team); err != nil {
		return UnitClaim{}, err
	}
	unitID, err := encodeAwardUnit(unit)
	if err != nil {
		return UnitClaim{}, err
	}
	spec := capability.AwardSpec{Claimant: p.Authority, Unit: unit.Kind, UnitID: unitID, Purpose: claimPurpose(unit.Kind), Delivery: capability.DeliveryDirect}
	if launcherClaimant(p.Capability) {
		spec.Delivery = capability.DeliveryBootstrap
	}
	var now time.Time
	row, err := tx.operator.loadAwardRowAtTx(ctx, tx, spec, &now)
	if err != nil {
		return UnitClaim{}, err
	}
	var deadline time.Time
	if row.expiry.Valid {
		deadline = time.Unix(0, row.expiry.Int64).UTC()
	}
	until, err := leaseBound(now, deadline, deref(p.Capability.ExpiresAt))
	if err != nil {
		return UnitClaim{}, err
	}
	chain, err := authorityChainTx(ctx, tx, p.Authority, false)
	if err != nil {
		return UnitClaim{}, err
	}
	if meteredPlacement(p.Capability, chain[len(chain)-1].principal.Capability) {
		selected, err := unitBillingPriceTx(ctx, tx, requirements.Selector, profile)
		if err != nil {
			return UnitClaim{}, err
		}
		row.selectedPrice = &selected
	}
	if tx.dialect == DialectPostgres {
		locked := row
		row.lockedInputs = &locked
	}
	row.holder, row.generation, row.lease = p.Capability.Subject.ID, row.generation+1, sql.NullInt64{Int64: until.UnixNano(), Valid: true}
	issued, err := tx.store.issueTx(ctx, tx, capability.IssueRequest{Kind: capability.Award, Award: &spec}, &row)
	if err != nil {
		return UnitClaim{}, err
	}
	// Issuance can start a billable interval after the initial lease check.
	now = tx.now(ctx)
	funded, err := fundedBoundTx(ctx, tx, team, unit, row.generation, now)
	if err != nil {
		return UnitClaim{}, err
	}
	preparation, err := bootstrapSliceBound(ctx, tx, issued.Capability, now)
	if err != nil {
		return UnitClaim{}, err
	}
	if until, err = leaseBoundTx(ctx, tx, issued.Capability.Prefix, now, until, funded, preparation); err != nil {
		return UnitClaim{}, err
	}
	claim := UnitClaim{Team: team, Kind: unit.Kind, RunID: string(unit.RunID), NodeID: string(unit.NodeID), SourceGeneration: unit.SourceGeneration, Award: runstate.ClaimAward{CapabilityPrefix: issued.Capability.Prefix, Holder: row.holder, Generation: runspec.ClaimGeneration(row.generation), LeaseExpiresAt: until}, Bearer: []byte(issued.Raw)}
	var current time.Time
	if unit.Kind == capability.UnitNode {
		actor := runstate.Actor{Kind: runstate.ActorHolder, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: issued.Capability.Prefix}, CapabilityPrefix: issued.Capability.Prefix, NodeFence: runspec.NodeFence{RunID: unit.RunID, NodeID: unit.NodeID, Holder: row.holder, Generation: runspec.ClaimGeneration(row.generation)}}
		_, err = transitionNodeTx(ctx, tx, team, nodeTransition{Ref: runspec.NodeRef{RunID: unit.RunID, NodeID: unit.NodeID}, To: runstate.NodeClaimed, Cause: runstate.CauseAward, Actor: actor, Extra: transitionExtra{Claim: &claim.Award}})
		if err == nil {
			if tx.store.usesPostgresClock() {
				var count, ns int64
				err = tx.QueryRowContext(ctx, `WITH placed AS (
      UPDATE nodes SET placement_reason=? WHERE team=? AND run_id=? AND node_id=? RETURNING 1
     ) SELECT COUNT(*), (extract(epoch FROM clock_timestamp())*1000000000)::bigint FROM placed`, placement, team, unit.RunID, unit.NodeID).Scan(&count, &ns)
				if err == nil {
					current = tx.store.monotonic(time.Unix(0, ns).UTC())
				}
			} else {
				_, err = tx.execContext(ctx, `UPDATE nodes SET placement_reason=? WHERE team=? AND run_id=? AND node_id=?`, placement, team, unit.RunID, unit.NodeID)
			}
		}
	} else {
		err = writeOwnerClaimTx(ctx, tx, claim)
	}
	if err != nil {
		return UnitClaim{}, err
	}
	deadline = until
	if current.IsZero() {
		current = tx.now(ctx)
	}
	if !deadline.After(current) {
		return UnitClaim{}, holderRefusal()
	}
	if unit.Kind == capability.UnitTrigger || unit.Kind == capability.UnitPlan {
		claim.Owner = runstate.OwnerLeaseRef{Kind: runstate.OwnerTrigger, EvalFence: runspec.EvalFence{RunID: unit.RunID, Holder: row.holder, Generation: runspec.ClaimGeneration(row.generation)}}
	}
	if unit.Kind == capability.UnitEval {
		claim.Owner = runstate.OwnerLeaseRef{Kind: runstate.OwnerEval, EvalFence: runspec.EvalFence{RunID: unit.RunID, SourceNodeID: unit.NodeID, SourceGeneration: runspec.ClaimGeneration(unit.SourceGeneration), Holder: row.holder, Generation: runspec.ClaimGeneration(row.generation)}}
	}
	if p.Capability.Purpose == capability.PurposeHere && unit.Kind == capability.UnitTrigger {
		observation := demand
		observation.CapabilityPrefix = claim.Award.CapabilityPrefix
		observation.Target, observation.Kinds = nil, nil
		observation.Labels = match.SelfAsserted(observation.Labels)
		body, err := json.Marshal(runnerPoll{UnitDemand: observation, ObservedAt: tx.now(ctx)})
		if err != nil {
			return UnitClaim{}, err
		}
		if _, err := tx.execContext(ctx, `UPDATE capabilities SET claim_observation_json=?,last_used_at=? WHERE team=? AND prefix=?`, body, tx.now(ctx).UnixNano(), team, observation.CapabilityPrefix); err != nil {
			return UnitClaim{}, err
		}
	}
	if err := recordClaimAwardTx(ctx, tx, team); err != nil {
		return UnitClaim{}, err
	}
	return claim, nil
}

func validateClaimUnit(unit UnitRef) error {
	if unit.RunID == "" {
		return authorityError(apierr.BadRequest, "claim requires a run")
	}
	switch unit.Kind {
	case capability.UnitTrigger, capability.UnitPlan:
		if unit.NodeID != "" || unit.SourceGeneration != 0 {
			return authorityError(apierr.BadRequest, "owner claim has a job identity")
		}
	case capability.UnitNode:
		if unit.NodeID == "" || unit.SourceGeneration != 0 {
			return authorityError(apierr.BadRequest, "invalid job claim identity")
		}
	case capability.UnitEval:
		if unit.NodeID == "" || unit.SourceGeneration < 0 {
			return authorityError(apierr.BadRequest, "invalid evaluation claim identity")
		}
	default:
		return authorityError(apierr.BadRequest, "unknown claim unit")
	}
	return nil
}

func claimPurpose(kind capability.UnitKind) capability.AwardPurpose {
	switch kind {
	case capability.UnitTrigger:
		return capability.PurposeTrigger
	case capability.UnitPlan:
		return capability.PurposePlan
	case capability.UnitEval:
		return capability.PurposeEval
	default:
		return capability.PurposeWork
	}
}

func (o *Operator) claimRefusalTx(ctx context.Context, tx *storeTx, demand UnitDemand, unit UnitRef) error {
	p, err := tx.ResolveAuthority(ctx, capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: demand.CapabilityPrefix})
	if err != nil {
		return err
	}
	team, err := tx.operator.claimTargetTeamTx(ctx, tx, p.Capability, unit)
	if err != nil {
		return err
	}
	diagnostic, err := explainUnitPlacementTx(ctx, tx, team, unit, demand)
	if err != nil {
		return err
	}
	if !diagnostic.ok() {
		return diagnostic.refused
	}
	if err := checkClaimableUnitTx(ctx, tx, team, unit); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return notFound("claim unit", string(unit.RunID))
		}
		return err
	}
	diagnostic, err = explainUnitFundingTx(ctx, tx, team, unit, diagnostic)
	if err != nil {
		return err
	}
	if !diagnostic.ok() {
		return diagnostic.refused
	}
	return errRankingHold
}

func (o *Operator) claimTargetTeamTx(ctx context.Context, tx *storeTx, claimant capability.Capability, unit UnitRef) (Team, error) {
	query, args := `SELECT team FROM runs WHERE id=? AND team=?`, []any{unit.RunID, claimant.Team}
	if capability.CloudLauncher(claimant) {
		query, args = `SELECT team FROM runs WHERE id=?`, []any{unit.RunID}
	}
	var team Team
	err := tx.QueryRowContext(ctx, query, args...).Scan(&team)
	if errors.Is(err, sql.ErrNoRows) {
		return "", notFound("run", string(unit.RunID))
	}
	return team, err
}

func lockClaimableUnitTx(ctx context.Context, tx *storeTx, team Team, claimant capability.Capability, unit UnitRef) error {
	if err := checkClaimantBindingTx(ctx, tx, claimant, unit); err != nil {
		return err
	}
	if err := lockOwnerUnitTx(ctx, tx, team, unit); err != nil {
		return err
	}
	if unit.Kind == capability.UnitNode {
		if _, err := lockControllerCapacityTx(ctx, tx, team, string(unit.RunID)); err != nil {
			return err
		}
	}
	if err := lockStateRunTx(ctx, tx, team, string(unit.RunID)); err != nil {
		return err
	}
	if err := checkClaimableUnitTx(ctx, tx, team, unit); err != nil {
		return err
	}
	return nil
}

type preparedUnitClaim struct {
	principal    capability.Principal
	team         Team
	profile      match.Profile
	requirements match.Demand
	ready        bool
}

func (op *Operator) prepareUnitClaimTx(ctx context.Context, tx *storeTx, demand UnitDemand, candidate claimHead) (preparedUnitClaim, error) {
	unit := candidate.Unit
	if err := validateClaimUnit(unit); err != nil {
		return preparedUnitClaim{}, err
	}
	if err := lockClaimQueueTx(ctx, tx); err != nil {
		return preparedUnitClaim{}, err
	}
	p, err := tx.ResolveAuthority(ctx, capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: demand.CapabilityPrefix})
	if err != nil {
		return preparedUnitClaim{}, err
	}
	if p.Capability.Subject.Kind == capability.SubjectLocal {
		if err := activeLocalRunnerTx(ctx, tx, demand.CapabilityPrefix); err != nil {
			return preparedUnitClaim{}, err
		}
	}
	team, err := op.claimTargetTeamTx(ctx, tx, p.Capability, unit)
	if err != nil {
		return preparedUnitClaim{}, err
	}
	validation := demand
	validation.Target = &unit
	if _, err = claimKinds(p.Capability, validation); err != nil {
		return preparedUnitClaim{}, err
	}
	named := demand
	named.Kinds = nil
	named.Target = &unit
	q := claimSQL{}
	err = claimInputsTx(ctx, tx, named, []capability.UnitKind{unit.Kind}, &q)
	if err != nil {
		return preparedUnitClaim{}, err
	}
	// safety: another award can move this team behind work seen during search.
	if candidate.Team != "" {
		q.ordinal = &candidate.Ordinal
	}
	q.facts[0].Named = boolInt(demand.Target != nil)
	query, err := q.query(q.facts, q.teams, q.rates, q.kinds, named, q.now)
	if err != nil {
		return preparedUnitClaim{}, err
	}
	ready := true
	if _, err := queryClaimTx(ctx, tx, &q, query); err != nil {
		if errors.Is(err, errClaimCapacityUnavailable) {
			ready = false
		} else {
			if errors.Is(err, ErrNotFound) && demand.Target != nil {
				err = tx.operator.claimRefusalTx(ctx, tx, demand, unit)
			}
			return preparedUnitClaim{}, err
		}
	}
	profile, requirements, err := readMatchingInputsTx(ctx, tx, named, unit, true)
	if err != nil {
		return preparedUnitClaim{}, err
	}
	if err := lockClaimableUnitTx(ctx, tx, team, p.Capability, unit); err != nil {
		return preparedUnitClaim{}, err
	}
	return preparedUnitClaim{principal: p, team: team, profile: profile, requirements: requirements, ready: ready}, nil
}
