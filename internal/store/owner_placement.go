package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// OwnerCanExecute checks private placement decisions against the authenticated owner.
func OwnerCanExecute(owner capability.Principal) func(runstate.NodeRow) bool {
	return func(node runstate.NodeRow) bool {
		p, c := node.OwnerExecution, owner.Capability
		return p != nil && p.Allowed && p.Owner == owner.Authority && p.Team == c.Team &&
			owner.Authority == (capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: c.Prefix}) &&
			c.Binding.Kind == capability.BindingTrigger && p.Generation > 0 && p.Generation == c.Binding.Generation &&
			p.Node.RunID == runspec.RunID(c.Binding.RunID) && p.Node == node.Ref && runspec.ClaimGeneration(p.NodeGeneration) == node.Generation &&
			p.SpecHash != "" && p.SpecHash == node.SpecHash
	}
}

func ownerClaimDemandTx(ctx context.Context, tx *storeTx, owner capability.Principal) (UnitDemand, error) {
	here, err := hereObserverTx(ctx, tx, owner)
	if err != nil {
		return UnitDemand{}, err
	}
	chain, err := authorityChainTx(ctx, tx, owner.Authority, false)
	if err != nil {
		return UnitDemand{}, err
	}
	if tx.store.claimProfiles != nil && !here {
		profile, err := tx.store.claimProfiles.ResolveClaimProfile(ctx, owner)
		if err == nil {
			err = checkRunnerLabelsTx(ctx, tx, chain, profile.Labels)
		}
		return UnitDemand{CapabilityPrefix: owner.Capability.Prefix, Labels: profile.Labels, OS: profile.OS, Arch: profile.Arch}, err
	}
	for _, ancestor := range chain {
		c := ancestor.principal.Capability
		if (!registeredClaimant(c) && !(here && c.Binding.RunID == owner.Capability.Binding.RunID)) || c.Subject != owner.Capability.Subject {
			continue
		}
		var body []byte
		if err := tx.QueryRowContext(ctx, `SELECT claim_observation_json FROM capabilities WHERE team=? AND prefix=?`, ancestor.principal.Capability.Team, ancestor.principal.Capability.Prefix).Scan(&body); err != nil {
			return UnitDemand{}, err
		}
		if len(body) == 0 {
			continue
		}
		var poll runnerPoll
		if err := json.Unmarshal(body, &poll); err != nil {
			return UnitDemand{}, err
		}
		if poll.ObservedAt.IsZero() || poll.ObservedAt.After(tx.now(ctx)) {
			continue
		}
		if err := checkRunnerLabelsTx(ctx, tx, chain, poll.Labels); err != nil {
			return UnitDemand{}, err
		}
		// The owner occupies its queue slot already; only the host profile carries into self-execution.
		return UnitDemand{CapabilityPrefix: owner.Capability.Prefix, Labels: poll.Labels, OS: poll.OS, Arch: poll.Arch}, nil
	}
	return UnitDemand{}, authorityError(hosterr.Unavailable, "self-claim host observation is unavailable")
}

func ownerExecutionEligibleTx(ctx context.Context, tx *storeTx, owner capability.Principal, ref runspec.NodeRef) (bool, error) {
	demand, ok, err := ownerExecutionDemandTx(ctx, tx, owner)
	if !ok || err != nil {
		return false, err
	}
	return ownerDemandEligibleTx(ctx, tx, owner, demand, ref)
}

func ownerPlacementRefused(err error) bool {
	var denied *apierr.Error
	return errors.As(err, &denied) && (denied.Code == hosterr.Forbidden || denied.Code == apierr.BadRequest)
}

// safety: ok=false means the owner has no current host observation, which is not an error.
func ownerExecutionDemandTx(ctx context.Context, tx *storeTx, owner capability.Principal) (UnitDemand, bool, error) {
	if owner.Capability.Subject.Kind == capability.SubjectLocal {
		if err := activeLocalRunnerTx(ctx, tx, owner.Capability.Prefix); err != nil {
			if errors.Is(err, ErrNotFound) {
				return UnitDemand{}, false, nil
			}
			return UnitDemand{}, false, err
		}
	}
	demand, err := ownerClaimDemandTx(ctx, tx, owner)
	if err != nil {
		var denied *apierr.Error
		if errors.As(err, &denied) && denied.Code == hosterr.Unavailable {
			return UnitDemand{}, false, nil
		}
		return UnitDemand{}, false, err
	}
	return demand, true, nil
}

func ownerDemandEligibleTx(ctx context.Context, tx *storeTx, owner capability.Principal, demand UnitDemand, ref runspec.NodeRef) (bool, error) {
	unit := UnitRef{Kind: capability.UnitNode, RunID: ref.RunID, NodeID: ref.NodeID}
	if _, err := claimKinds(owner.Capability, UnitDemand{Target: &unit}); err != nil {
		return false, nil
	}
	demand.Target, demand.Kinds = &unit, nil
	q := claimSQL{projected: true}
	query, err := claimQueryTx(ctx, tx, demand, []capability.UnitKind{unit.Kind}, &q)
	if err != nil {
		return false, err
	}
	var team Team
	var selected UnitRef
	err = tx.QueryRowContext(ctx, query, q.args...).Scan(&team, &selected.RunID, &selected.NodeID, &selected.SourceGeneration, &selected.Kind)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// safety: the one owner placement rule for a run's jobs, or for only the named ones; a full
// owner read and a held read's placement probe both decide by it.
func ownerAllowedTx(ctx context.Context, tx *storeTx, owner capability.Principal, only []runspec.NodeID) (map[runspec.NodeRef]bool, error) {
	demand, observed, err := ownerExecutionDemandTx(ctx, tx, owner)
	// safety: placement refusal stops execution without revoking visibility of held work.
	if err != nil && !ownerPlacementRefused(err) {
		return nil, err
	}
	if !observed || err != nil {
		return nil, nil //nolint:nilerr // safety: a refused placement denies every job, as no observation does.
	}
	return ownerEligibleNodesTx(ctx, tx, owner, demand, only, true)
}

func ownerEligibleNodesTx(ctx context.Context, tx *storeTx, owner capability.Principal, demand UnitDemand, only []runspec.NodeID, checkGroups bool) (_ map[runspec.NodeRef]bool, err error) {
	unit := UnitRef{Kind: capability.UnitNode, RunID: runspec.RunID(owner.Capability.Binding.RunID)}
	if _, err := claimKinds(owner.Capability, UnitDemand{Target: &unit}); err != nil {
		return nil, nil
	}
	demand.Target, demand.Kinds = nil, nil
	q := claimSQL{projected: true}
	if only != nil {
		// perf: one parameter carries the whole list, which has no bound on its length.
		named, err := json.Marshal(only)
		if err != nil {
			return nil, err
		}
		q.projectedNodes = string(named)
	}
	query, err := claimQueryTx(ctx, tx, demand, []capability.UnitKind{capability.UnitNode}, &q)
	if err != nil {
		return nil, err
	}
	if checkGroups {
		groups := q.at(q.blob("n.execution_json"), "concurrency")
		query = `SELECT p.*, CASE WHEN n.claimed_by IS NULL THEN ` + groups + ` END, n.group_wait_started_at
			FROM (` + query + `) p JOIN nodes n ON n.team=p.team AND n.run_id=p.run_id AND n.node_id=p.node_id`
	}
	rows, err := tx.queryContext(ctx, query, q.args...)
	if err != nil {
		return nil, err
	}
	defer closeRowsInto(rows, &err)
	eligible := make(map[runspec.NodeRef]bool)
	var constrained []runstate.NodeRow
	for rows.Next() {
		var team Team
		var selected UnitRef
		columns := []any{&team, &selected.RunID, &selected.NodeID, &selected.SourceGeneration, &selected.Kind}
		var groups sql.NullString
		var started sql.NullInt64
		if checkGroups {
			columns = append(columns, &groups, &started)
		}
		if err := rows.Scan(columns...); err != nil {
			return nil, err
		}
		ref := runspec.NodeRef{RunID: selected.RunID, NodeID: selected.NodeID}
		eligible[ref] = true
		if groups.Valid && groups.String != "[]" {
			row := runstate.NodeRow{Ref: ref, GroupWaitStartedAt: stateTime(started)}
			if err := json.Unmarshal([]byte(groups.String), &row.Execution.Concurrency); err != nil {
				return nil, err
			}
			constrained = append(constrained, row)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(constrained) == 0 {
		return eligible, nil
	}
	probe := *tx
	probe.snapshotRead = true
	probe.claimCapacity = &claimCapacitySearch{accounting: make(map[claimCapacityKey]concurrencyAccounting), queues: make(map[claimCapacityKey]queueOrder)}
	var host string
	for _, row := range constrained {
		// safety: the claim transaction starts and expires group wait timers.
		// It must see the first attempt and the first attempt past the deadline.
		if groupWaitExpired(row, tx.now(ctx)) || row.GroupWaitStartedAt == nil && hasGroupWaitTimeout(row) {
			continue
		}
		fits, err := nodeClaimCapacityReadyTx(ctx, &probe, owner.Capability.Prefix, Team(owner.Capability.Team), row, &host)
		if err != nil {
			return nil, err
		}
		if !fits {
			delete(eligible, row.Ref)
		}
	}
	return eligible, nil
}
