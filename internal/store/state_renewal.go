package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

// RenewNodeClaim extends only a live exact claim and its continuously retained capacity.
func (t *Tenant) RenewNodeClaim(ctx context.Context, ref runspec.NodeRef, actor runstate.Actor) (runstate.LeaseBeat, error) {
	var beat runstate.LeaseBeat
	err := t.s.inUnitRenewalTx(ctx, func(tx *storeTx) error {
		if err := lockActorTx(ctx, tx, actor); err != nil {
			return err
		}
		return t.renewNodeClaimTx(ctx, tx, ref, actor, &beat, nil)
	})
	return beat, err
}

var errLateHoldDrain = errors.New("billing hold drain elapsed")

// safety: a late hold commits its stop and cancellation without renewing the lease.
// Report the holder refusal only after the transaction, including any conflict retries, commits.
func (s *Store) inUnitRenewalTx(ctx context.Context, renew func(*storeTx) error) error {
	var lateHold bool
	err := s.inTx(ctx, func(tx *storeTx) error {
		err := renew(tx)
		lateHold = errors.Is(err, errLateHoldDrain)
		if lateHold {
			return nil
		}
		return err
	})
	if err == nil && lateHold {
		return holderRefusal()
	}
	return err
}

func (t *Tenant) renewNodeClaimTx(ctx context.Context, tx *storeTx, ref runspec.NodeRef, actor runstate.Actor, beat *runstate.LeaseBeat, directAward *capability.BillingProvenance) error {
	if err := prepareStateActorTx(ctx, tx, t.team, string(ref.RunID), actor); err != nil {
		return err
	}
	if err := lockStateRunTx(ctx, tx, t.team, string(ref.RunID)); err != nil {
		return err
	}
	row, err := scanLifecycleNode(tx.QueryRowContext(ctx, `SELECT `+lifecycleNodeColumns+` FROM nodes WHERE team=? AND run_id=? AND node_id=?`, t.team, ref.RunID, ref.NodeID), ref.RunID)
	if errors.Is(err, sql.ErrNoRows) {
		return notFound("job", string(ref.NodeID))
	}
	if err != nil {
		return err
	}
	if err = checkHolderTx(ctx, tx, t.team, row, actor); err != nil {
		return err
	}
	var cancelled bool
	var reason string
	if err := tx.QueryRowContext(ctx, `SELECT cancel_requested_at IS NOT NULL,cancel_reason FROM runs WHERE team=? AND id=?`, t.team, ref.RunID).Scan(&cancelled, &reason); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return notFound("run", string(ref.RunID))
		}
		return err
	}
	*beat = runstate.LeaseBeat{CancelRequested: row.CancelRequestedAt != nil || cancelled, CancelReason: reason}
	if row.CancelRequestedAt != nil {
		beat.CancelReason = row.CancelReason
	}
	unit := UnitRef{Kind: capability.UnitNode, RunID: ref.RunID, NodeID: ref.NodeID}
	billing := nodeBillingRenewal{directAward: directAward, attempt: int64(row.Attempt), compute: !beat.CancelRequested}
	var holdStop renewalHoldStop
	funded, err := renewUnitBillingTx(ctx, tx, t.team, unit, int64(row.Generation), beat, &billing, &holdStop)
	if err != nil {
		return err
	}
	if err := checkHolderTx(ctx, tx, t.team, row, actor); err != nil {
		return err
	}
	now := tx.now(ctx)
	expiry, err := leaseBoundTx(ctx, tx, actor.CapabilityPrefix, now, funded)
	if err != nil {
		return holdStop.leaseError(ctx, tx, now, err)
	}
	if _, err = tx.execContext(ctx, `UPDATE nodes SET lease_expires_at=?,last_heartbeat=? WHERE team=? AND run_id=? AND node_id=? AND generation=? AND claimed_by=?`, expiry.UnixNano(), now.UnixNano(), t.team, ref.RunID, ref.NodeID, actor.Generation, actor.Holder); err != nil {
		return err
	}
	if err = renewCapacityTx(ctx, tx, t.team, string(ref.RunID), string(ref.NodeID), expiry); err != nil {
		return err
	}
	beat.ExpiresAt = expiry
	return observeUnitTx(ctx, tx, actor.CapabilityPrefix)
}

var ownerNodeRenewalSQL = `UPDATE nodes SET lease_expires_at=?,last_heartbeat=?
 WHERE team=? AND run_id=? AND status<>'done' AND cancel_requested_at IS NULL AND claimed_by=? AND lease_expires_at>? AND owner_capability_prefix=?
 AND EXISTS (SELECT 1 FROM capabilities c WHERE c.team=nodes.team AND c.prefix=nodes.capability_prefix AND ` + liveCredentialSQL("c.") + `)`

func (t *Tenant) renewOwnerTx(ctx context.Context, tx *storeTx, actor runstate.Actor, beat *runstate.LeaseBeat) error {
	runID := actor.Owner.RunID
	if runID == "" {
		return errors.New("owner renewal requires a run")
	}
	if err := prepareStateActorTx(ctx, tx, t.team, string(runID), actor); err != nil {
		return err
	}
	if err := checkOwnerLeaseTx(ctx, tx, t.team, actor, string(runID)); err != nil {
		return err
	}
	if err := lockStateRunTx(ctx, tx, t.team, string(runID)); err != nil {
		return err
	}
	var finished, cancelled sql.NullInt64
	var reason string
	if err := tx.QueryRowContext(ctx, `SELECT finished_at,cancel_requested_at,cancel_reason FROM runs WHERE team=? AND id=?`, t.team, runID).Scan(&finished, &cancelled, &reason); err != nil {
		return err
	}
	if err := checkOwnerLeaseTx(ctx, tx, t.team, actor, string(runID)); err != nil {
		return err
	}
	if finished.Valid {
		return holderRefusal()
	}
	ownerCancelled := false
	if actor.Owner.Kind != runstate.OwnerController {
		if err := tx.QueryRowContext(ctx, `SELECT cancel_requested_at IS NOT NULL FROM triggers WHERE team=? AND id=?`, t.team, runID).Scan(&ownerCancelled); err != nil {
			return err
		}
	}
	*beat = runstate.LeaseBeat{CancelRequested: cancelled.Valid || ownerCancelled, CancelReason: reason}
	now := tx.now(ctx)
	funded, err := renewOwnedNodesBillingTx(ctx, tx, t.team, actor, now)
	lateHold := errors.Is(err, errLateHoldDrain)
	if err != nil && !lateHold {
		return err
	}
	var unit UnitRef
	var holdStop renewalHoldStop
	if actor.Owner.Kind == runstate.OwnerTrigger {
		if unit, err = ownerUnitTx(ctx, tx, t.team, string(runID)); err != nil {
			return err
		}
		bound, err := renewUnitBillingTx(ctx, tx, t.team, unit, int64(actor.Owner.Generation), beat, nil, &holdStop)
		if err != nil {
			return err
		}
		funded = append(funded, bound)
	}
	if lateHold {
		return errLateHoldDrain
	}
	if err := checkOwnerLeaseTx(ctx, tx, t.team, actor, string(runID)); err != nil {
		return err
	}
	now = tx.now(ctx)
	var expiry time.Time
	if actor.Owner.Kind == runstate.OwnerController {
		drain, drainErr := cancelDrainTx(ctx, tx, t.team, string(runID), "")
		if drainErr != nil {
			return drainErr
		}
		expiry, err = leaseBound(now, append(funded, drain, now.Add(controllerOwnedHorizon))...)
	} else {
		expiry, err = leaseBoundTx(ctx, tx, actor.CapabilityPrefix, now, funded...)
	}
	if err != nil {
		return holdStop.leaseError(ctx, tx, now, err)
	}
	if actor.Owner.Kind != runstate.OwnerController {
		if _, err = tx.execContext(ctx, `UPDATE triggers SET lease_expires_at=? WHERE team=? AND id=? AND generation=? AND claimed_by=?`, expiry.UnixNano(), t.team, runID, actor.Owner.Generation, actor.Owner.Holder); err != nil {
			return err
		}
	}
	// safety: awards parent to the claimant root; only the persisted self-claim fence identifies jobs this owner may renew.
	_, err = tx.execContext(ctx, ownerNodeRenewalSQL, expiry.UnixNano(), now.UnixNano(), t.team, runID, actor.Owner.Holder, now.UnixNano(), actor.CapabilityPrefix, now.UnixNano(), now.UnixNano())
	if err != nil {
		return err
	}
	if err = renewCapacityTx(ctx, tx, t.team, string(runID), "", expiry); err != nil {
		return err
	}
	beat.ExpiresAt = expiry
	if actor.Owner.Kind == runstate.OwnerTrigger {
		return observeUnitTx(ctx, tx, actor.CapabilityPrefix)
	}
	return nil
}

func lockActorTx(ctx context.Context, tx *storeTx, actor runstate.Actor) error {
	if actor.CapabilityPrefix == "" {
		return nil
	}
	return tx.operator.lockAuthorityTx(ctx, tx, []capability.AuthorityRef{actor.Authority}, actor.CapabilityPrefix)
}
