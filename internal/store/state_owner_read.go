package store

import (
	"context"
	"slices"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

// ReadOwnerSnapshot reads scheduling state and its current owner authority in one snapshot.
// Cancellation remains observable while the owner drains its still-held lease.
func (t *Tenant) ReadOwnerSnapshot(ctx context.Context, authority capability.AuthorityRef, runID string) (RunSnapshot, error) {
	return t.readOwnerSnapshot(ctx, authority, runID, nil)
}

// ReadOwnerNode reads one node under the live owner's authority without projecting placement.
func (t *Tenant) ReadOwnerNode(ctx context.Context, authority capability.AuthorityRef, ref runspec.NodeRef) (runstate.NodeRow, error) {
	snapshot, err := t.readOwnerSnapshot(ctx, authority, string(ref.RunID), &ref)
	if err != nil {
		return runstate.NodeRow{}, err
	}
	for _, node := range snapshot.Nodes {
		if node.Ref == ref {
			return node, nil
		}
	}
	return runstate.NodeRow{}, ErrNotFound
}

func (t *Tenant) readOwnerSnapshot(ctx context.Context, authority capability.AuthorityRef, runID string, target *runspec.NodeRef) (snapshot RunSnapshot, err error) {
	defer func() { err = snapshotReadError(ctx, err) }()
	tx, err := t.s.beginCommittedReadTx(ctx)
	if err != nil {
		return RunSnapshot{}, err
	}
	defer rollbackOrLog(tx)
	owner, err := t.ownerReadTx(ctx, tx, authority, runID)
	if err != nil {
		return RunSnapshot{}, err
	}
	c := owner.principal.Capability
	if target == nil {
		snapshot, err = readSnapshotTx(ctx, tx, t.team, runID)
	} else {
		snapshot.StoreNow = tx.now(ctx)
		var node runstate.NodeRow
		node, err = readNodeTx(ctx, tx, t.team, *target)
		snapshot.Nodes = []runstate.NodeRow{node}
	}
	if err != nil {
		return RunSnapshot{}, err
	}
	snapshot.AuthorityUntil = owner.until
	if c.Unit == capability.UnitTrigger && target == nil && len(snapshot.Nodes) > 0 {
		eligible, err := ownerAllowedTx(ctx, tx, owner.principal, nil)
		if err != nil {
			return RunSnapshot{}, err
		}
		for i := range snapshot.Nodes {
			node := &snapshot.Nodes[i]
			node.OwnerExecution = &runstate.OwnerExecution{Owner: authority, Team: string(t.team), Generation: c.Binding.Generation, Node: node.Ref, NodeGeneration: int64(node.Generation), SpecHash: node.SpecHash, Allowed: eligible[node.Ref]}
		}
	}
	if err := tx.Commit(); err != nil {
		return RunSnapshot{}, err
	}
	return snapshot, nil
}

// OwnerPlacementProbe reports which of the named jobs the live owner of a trigger may
// now run, under the same authority check as ReadOwnerSnapshot and by the same
// placement rule, without reading the run's state. Allowed lists only named jobs.
type OwnerPlacementProbe struct {
	Allowed        map[runspec.NodeID]bool
	StoreNow       time.Time
	AuthorityUntil time.Time
}

// ProbeOwnerPlacement re-checks only placement for jobs a held owner snapshot showed
// waiting, so a held read can poll placement inputs that carry no commit signal.
func (t *Tenant) ProbeOwnerPlacement(ctx context.Context, authority capability.AuthorityRef, runID string, jobs []runspec.NodeID) (probe OwnerPlacementProbe, err error) {
	defer func() { err = snapshotReadError(ctx, err) }()
	tx, err := t.s.beginCommittedReadTx(ctx)
	if err != nil {
		return OwnerPlacementProbe{}, err
	}
	defer rollbackOrLog(tx)
	owner, err := t.ownerReadTx(ctx, tx, authority, runID)
	if err != nil {
		return OwnerPlacementProbe{}, err
	}
	probe = OwnerPlacementProbe{Allowed: map[runspec.NodeID]bool{}, StoreNow: tx.now(ctx), AuthorityUntil: owner.until}
	if owner.principal.Capability.Unit == capability.UnitTrigger && len(jobs) > 0 {
		eligible, err := ownerAllowedTx(ctx, tx, owner.principal, jobs)
		if err != nil {
			return OwnerPlacementProbe{}, err
		}
		for _, job := range jobs {
			probe.Allowed[job] = eligible[runspec.NodeRef{RunID: runspec.RunID(runID), NodeID: job}]
		}
	}
	return probe, tx.Commit()
}

type ownerRead struct {
	principal capability.Principal
	until     time.Time
}

// safety: the one authority and fence check for owner reads; a held probe and a full read
// refuse exactly the same owners.
func (t *Tenant) ownerReadTx(ctx context.Context, tx *storeTx, authority capability.AuthorityRef, runID string) (ownerRead, error) {
	chain, err := teamAuthorityChainTx(ctx, tx, t.team, authority, true, sameTeam)
	if err != nil {
		return ownerRead{}, err
	}
	p := chain[0].principal
	c := p.Capability
	rule, grant := capability.BindRunOfTrigger, capability.TriggerHost
	switch c.Unit {
	case capability.UnitPlan:
		rule, grant = capability.BindPlanOwner, capability.DataRead
	case capability.UnitEval:
		rule, grant = capability.BindSourceReport, capability.DataRead
	}
	if c.Audience != capability.Controller || !slices.Contains(c.Grants, grant) {
		return ownerRead{}, bindingRefusal()
	}
	if err := checkRelationTx(ctx, tx, p, rule, capability.Target{RunID: runID}); err != nil {
		return ownerRead{}, err
	}
	state, err := authenticationBindingTx(ctx, tx, c)
	if err != nil {
		return ownerRead{}, err
	}
	if c.Unit != capability.UnitEval && (state.FinishedAt != nil || state.Current.Holder != c.Binding.Holder || state.Current.Generation != c.Binding.Generation || !state.LeaseExpiresAt.After(tx.now(ctx))) {
		return ownerRead{}, bindingRefusal()
	}
	return ownerRead{principal: p, until: authorityUntil(chain, state)}, nil
}

// safety: a held owner read must re-check authority when any ancestor expires or its rotation
// grace ends, and when the owner's or evaluation's lease lapses.
func authorityUntil(chain []authorityNode, state capability.BindingState) time.Time {
	var until time.Time
	earliest := func(at *time.Time) {
		if at != nil && !at.IsZero() && (until.IsZero() || at.Before(until)) {
			until = *at
		}
	}
	for _, node := range chain {
		c := node.principal.Capability
		earliest(c.ExpiresAt)
		earliest(c.RevokedAt)
		earliest(c.Binding.Deadline)
	}
	earliest(&state.LeaseExpiresAt)
	if state.Expansion != nil {
		earliest(&state.Expansion.ExpiresAt)
	}
	return until
}
