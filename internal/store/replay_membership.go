package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// ReadReplayMembership lists the member job IDs of the accepted expansions on ref's generator ancestry, nearest
// first, for a host that may read only its own node. In one snapshot it checks that authority holds the live direct
// award for ref and that every listed member's persisted declaration hash equals its accepted declaration. It
// returns no declarations or hashes, and a job outside any expansion has an empty membership.
func (t *Tenant) ReadReplayMembership(ctx context.Context, authority capability.AuthorityRef, ref runspec.NodeRef) (_ runstate.ReplayMembership, err error) {
	defer func() { err = snapshotReadError(ctx, err) }()
	tx, err := t.s.beginSnapshotReadTx(ctx)
	if err != nil {
		return runstate.ReplayMembership{}, err
	}
	defer rollbackOrLog(tx) //nolint:contextcheck // Rollback uses the context captured by beginTx.
	if err := t.replayAwardTx(ctx, tx, authority, ref); err != nil {
		return runstate.ReplayMembership{}, err
	}
	expansions, _, err := readAcceptedExpansionsTx(ctx, tx, t.team, string(ref.RunID))
	if err != nil {
		return runstate.ReplayMembership{}, err
	}
	plans := make([]nodewire.PlanDoc, len(expansions))
	parents := map[string]int{}
	for i, expansion := range expansions {
		if json.Unmarshal(expansion.Body, &plans[i]) != nil || plans[i].Jobs == nil {
			return runstate.ReplayMembership{}, replayDrift("accepted expansion is malformed")
		}
		for _, job := range plans[i].Jobs {
			if _, duplicate := parents[job.ID]; duplicate || job.ID == "" {
				return runstate.ReplayMembership{}, replayDrift("accepted expansions have ambiguous job membership")
			}
			parents[job.ID] = i
		}
	}
	var out runstate.ReplayMembership
	if _, generated := parents[string(ref.NodeID)]; !generated {
		return out, nil
	}
	persisted, err := readSpecHashesTx(ctx, tx, t.team, ref.RunID)
	if err != nil {
		return runstate.ReplayMembership{}, err
	}
	visited := map[int]bool{}
	for id := string(ref.NodeID); ; {
		i, generated := parents[id]
		if !generated {
			return out, nil
		}
		if visited[i] {
			return runstate.ReplayMembership{}, replayDrift("generator ancestry contains a cycle")
		}
		visited[i] = true
		expansion := runstate.ReplayExpansion{Source: expansions[i].Source, SourceGeneration: expansions[i].SourceGeneration, BodyHash: expansions[i].BodyHash}
		for _, job := range plans[i].Jobs {
			accepted, err := runspec.CanonicalHash(job)
			if err != nil {
				return runstate.ReplayMembership{}, err
			}
			hash, exists := persisted[job.ID]
			if !exists {
				return runstate.ReplayMembership{}, replayDrift("accepted expansion member has no persisted job")
			}
			if hash != string(accepted) {
				return runstate.ReplayMembership{}, replayDrift("persisted job differs from its accepted declaration")
			}
			expansion.Members = append(expansion.Members, job.ID)
		}
		out.Expansions = append(out.Expansions, expansion)
		id = string(expansions[i].Source.NodeID)
	}
}

// perf: one statement reads every job's persisted hash, so a read costs the same at 3 members as at 256.
func readSpecHashesTx(ctx context.Context, tx *storeTx, team Team, run runspec.RunID) (map[string]string, error) {
	rows, err := tx.queryContext(ctx, `SELECT node_id,spec_hash FROM nodes WHERE team=? AND run_id=?`, team, run)
	if err != nil {
		return nil, err
	}
	hashes := map[string]string{}
	for rows.Next() {
		var id, hash string
		if err := rows.Scan(&id, &hash); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		hashes[id] = hash
	}
	return hashes, errors.Join(rows.Err(), rows.Close())
}

// safety: only the award the job's row currently names, live, direct and uncancelled, may read for exactly ref.
// An award issued before its job started carries attempt zero and, as in authentication, holds the current attempt.
func (t *Tenant) replayAwardTx(ctx context.Context, tx *storeTx, authority capability.AuthorityRef, ref runspec.NodeRef) error {
	chain, err := teamAuthorityChainTx(ctx, tx, t.team, authority, true, sameTeam)
	if err != nil {
		return err
	}
	p := chain[0].principal
	c, b := p.Capability, p.Capability.Binding
	if c.Unit != capability.UnitNode || c.Delivery != capability.DeliveryDirect || c.Audience != capability.Controller || !slices.Contains(c.Grants, capability.DataRead) {
		return bindingRefusal()
	}
	if err := checkRelationTx(ctx, tx, p, capability.BindOwnNode, capability.Target{RunID: string(ref.RunID), NodeID: string(ref.NodeID)}); err != nil {
		return err
	}
	state, err := authenticationBindingTx(ctx, tx, c)
	if err != nil {
		return err
	}
	current := state.Current
	if state.FinishedAt != nil || state.RunFinished || state.RunCancelled || !state.LeaseExpiresAt.After(tx.now(ctx)) ||
		current.Holder == "" || current.Holder != b.Holder || b.Generation <= 0 || current.Generation != b.Generation || b.Attempt != 0 && current.Attempt != b.Attempt {
		return bindingRefusal()
	}
	var awarded string
	err = tx.QueryRowContext(ctx, `SELECT capability_prefix FROM nodes WHERE team=? AND run_id=? AND node_id=?`, t.team, ref.RunID, ref.NodeID).Scan(&awarded)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (awarded == "" || awarded != c.Prefix) {
		return bindingRefusal()
	}
	return err
}

func replayDrift(message string) error {
	return &apierr.Error{Code: hosterr.PlanDrift, Message: message}
}
