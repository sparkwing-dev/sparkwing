package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// ReadRunners reads this tenant's accepted runner observations and current awards in one snapshot.
func (t *Tenant) ReadRunners(ctx context.Context) (capability.RunnerSnapshot, error) {
	tx, err := t.s.beginSnapshotReadTx(ctx)
	if err != nil {
		return capability.RunnerSnapshot{}, err
	}
	defer rollbackOrLog(tx)
	out := capability.RunnerSnapshot{Now: tx.now(ctx), Runners: []capability.RunnerObservation{}}
	indices := map[string]int{}
	agents, err := registeredAgentsTx(ctx, tx, t.team)
	if err != nil {
		return capability.RunnerSnapshot{}, err
	}
	for _, agent := range agents {
		row := capability.RunnerObservation{ID: "machine:" + agent.CapabilityPrefix, Team: string(t.team), Runner: nodewire.RunnerIdentity{Name: agent.Name, Type: "runner", Labels: slices.Clone(agent.Profile.Labels)}, Location: agent.Profile.Location, LastSeen: agent.LastSeen, ActiveJobs: []string{}}
		if agent.poll != nil {
			row.MaxConcurrent = agent.poll.MaxConcurrent
		}
		if row.LastSeen.After(out.Now) {
			return capability.RunnerSnapshot{}, authorityError(hosterr.IntegrityFailure, "runner observation is in the future")
		}
		indices[agent.CapabilityPrefix] = len(out.Runners)
		out.Runners = append(out.Runners, row)
	}
	prefixes, err := currentRunnerAwardsTx(ctx, tx, t.team)
	if err != nil {
		return capability.RunnerSnapshot{}, err
	}
	for _, prefix := range prefixes {
		if err := appendRunnerAwardTx(ctx, tx, t.team, prefix, indices, &out); err != nil {
			return capability.RunnerSnapshot{}, err
		}
	}
	for i := range out.Runners {
		slices.Sort(out.Runners[i].ActiveJobs)
		out.Runners[i].ActiveJobs = slices.Compact(out.Runners[i].ActiveJobs)
	}
	if err := tx.Commit(); err != nil {
		return capability.RunnerSnapshot{}, err
	}
	return out, nil
}

func unavailableRunner(err error) bool {
	var denied *apierr.Error
	return errors.As(err, &denied) && denied.Code == hosterr.Unauthenticated
}

func currentRunnerAwardsTx(ctx context.Context, tx *storeTx, team Team) ([]string, error) {
	now := tx.now(ctx).UnixNano()
	rows, err := tx.queryContext(ctx, runnerAwardsSQL(tx.dialect), team, now, team, now, team, now, team, now, now)
	if err != nil {
		return nil, err
	}
	return scanPrefixes(rows)
}

// perf: CROSS JOIN keeps SQLite on the team's held leases before looking up capabilities and runs by key.
func runnerAwardsSQL(dialect Dialect) string {
	return `WITH held(run_id,prefix,holder,kind,node_id,generation,eval_generation) AS (
 SELECT run_id,capability_prefix,claimed_by,'node',node_id,generation,CAST(NULL AS BIGINT) FROM nodes
 WHERE team=? AND claimed_by IS NOT NULL AND lease_expires_at>? AND status<>'done'
 UNION ALL
 SELECT id,capability_prefix,claimed_by,unit_kind,NULL,generation,NULL FROM triggers
 WHERE team=? AND status='claimed' AND lease_expires_at>? AND finished_at IS NULL
 UNION ALL
 SELECT run_id,capability_prefix,claimed_by,'eval',source_node_id,source_generation,generation FROM eval_units
 WHERE team=? AND status IN ('claimed','running') AND lease_expires_at>?
)
SELECT c.prefix FROM held h CROSS JOIN capabilities c CROSS JOIN runs r
 WHERE c.prefix=h.prefix AND c.team=? AND c.bind_run=h.run_id AND c.bind_holder=h.holder
 AND c.unit_kind=h.kind AND c.bind_generation=h.generation
 AND (h.node_id IS NULL OR c.bind_node=h.node_id) AND (h.eval_generation IS NULL OR c.eval_unit_generation=h.eval_generation)
 AND r.id=h.run_id AND r.team=c.team
 AND c.audience='controller' AND c.issuance IN ('award','exchange') AND ` + liveCredentialSQL("c.") + `
 AND (CASE WHEN r.finished_at IS NOT NULL OR r.status NOT IN ('pending','running') THEN FALSE
 WHEN c.unit_kind<>'eval' THEN TRUE
 ELSE (SELECT ` + evaluationSourceSQL(&claimSQL{dialect: dialect}, "n") + ` FROM nodes n
 WHERE n.team=c.team AND n.run_id=r.id AND n.node_id=h.node_id AND n.generation=h.generation) END)
 ORDER BY c.prefix`
}

func appendRunnerAwardTx(ctx context.Context, tx *storeTx, team Team, prefix string, indices map[string]int, out *capability.RunnerSnapshot) error {
	chain, err := teamAuthorityChainTx(ctx, tx, team, capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: prefix}, false, sameTeam)
	if unavailableRunner(err) {
		return nil
	}
	if err != nil {
		return err
	}
	c := chain[0].principal.Capability
	if c.Billing == nil {
		return authorityError(hosterr.IntegrityFailure, "invalid runner award")
	}
	key := c.Billing.ReservationID
	for _, ancestor := range chain[1:] {
		parent := ancestor.principal.Capability
		if c.Billing.ExecutorClass == "runner" && registeredClaimant(parent) || c.Billing.ExecutorClass == "local" && parent.Subject.Kind == capability.SubjectLocal {
			key = parent.Prefix
			break
		}
		if c.Billing.ExecutorClass == tierHere && parent.Purpose == capability.PurposeHere && parent.Billing != nil {
			key = parent.Billing.ReservationID
			break
		}
	}
	var at sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT last_used_at FROM capabilities WHERE team=? AND prefix=?`, team, prefix).Scan(&at); err != nil {
		return err
	}
	seen := c.IssuedAt
	if at.Valid {
		seen = time.Unix(0, at.Int64).UTC()
	}
	if seen.After(tx.now(ctx)) {
		return authorityError(hosterr.IntegrityFailure, "runner observation is in the future")
	}
	i, found := indices[key]
	if !found {
		location := "local"
		if c.Billing.ExecutorClass == TierCloud {
			location = TierCloud
		}
		i, indices[key] = len(out.Runners), len(out.Runners)
		out.Runners = append(out.Runners, capability.RunnerObservation{ID: "award:" + key, Team: string(team), Runner: nodewire.RunnerIdentity{Name: c.Binding.Holder, Type: c.Billing.ExecutorClass}, Location: location, ActiveJobs: []string{}})
	}
	row := &out.Runners[i]
	if seen.After(row.LastSeen) {
		row.LastSeen = seen
	}
	// safety: trigger owners wait for jobs under a separate bound and consume no job slot.
	if c.Billing.ExecutorClass == "runner" && c.Unit == capability.UnitTrigger {
		return nil
	}
	job := c.Binding.RunID
	if c.Binding.NodeID != "" {
		job += "/" + c.Binding.NodeID
	}
	row.ActiveJobs = append(row.ActiveJobs, job)
	return nil
}

func observeUnitTx(ctx context.Context, tx *storeTx, prefix string) error {
	chain, err := authorityChainTx(ctx, tx, capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: prefix}, false)
	if err != nil {
		return err
	}
	for i, ancestor := range chain {
		if i != 0 && !registeredClaimant(ancestor.principal.Capability) {
			continue
		}
		c := ancestor.principal.Capability
		result, err := tx.execContext(ctx, `UPDATE capabilities SET last_used_at=? WHERE prefix=? AND COALESCE(team,'')=?`, tx.now(ctx).UnixNano(), c.Prefix, c.Team)
		if err != nil {
			return err
		}
		if err := requireOneRow(result, "runner observation"); err != nil {
			return err
		}
	}
	return nil
}
