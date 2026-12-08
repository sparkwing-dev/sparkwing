package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

// OwnerSnapshotRows contains a full or partial projection and the weak version
// for that projection. An unchanged read can return only placement wait inputs.
type OwnerSnapshotRows struct {
	Snapshot    RunSnapshot
	Version     string
	Delta       bool
	Allowed     []runspec.NodeID
	SpecOmitted string
}

// perf: bound catch-up work by writes since the baseline, even after a disconnected owner returns.
const maxOwnerSnapshotRevisions = 4096

// ReadOwnerSnapshotRows reads rows, their high-water mark, and current placement
// in the same authorized snapshot. Unsupported stores use the full projection.
func (t *Tenant) ReadOwnerSnapshotRows(ctx context.Context, authority capability.AuthorityRef, runID, after, heldSpec string, hold bool) (result OwnerSnapshotRows, err error) {
	if t.s.dialect != DialectSQLite {
		snapshot, err := t.ReadOwnerSnapshot(ctx, authority, runID)
		return OwnerSnapshotRows{Snapshot: snapshot}, err
	}
	defer func() { err = snapshotReadError(ctx, err) }()
	tx, err := t.s.beginCommittedReadTx(ctx)
	if err != nil {
		return result, err
	}
	defer rollbackOrLog(tx) //nolint:contextcheck // Rollback uses the context captured by beginTx.
	owner, err := t.ownerReadTx(ctx, tx, authority, runID)
	if err != nil {
		return result, err
	}
	result.Snapshot.StoreNow, result.Snapshot.AuthorityUntil = tx.now(ctx), owner.until
	c := owner.principal.Capability
	revision, err := scanRunRevision(tx.QueryRowContext(ctx, runRevisionQuery, t.team, runID))
	if err != nil {
		return result, err
	}
	var eligible map[runspec.NodeRef]bool
	if c.Unit == capability.UnitTrigger {
		candidates, err := readOwnerPlacementCandidates(ctx, tx, t.team, runID, c.Prefix)
		if err != nil {
			return result, err
		}
		if len(candidates) > 0 {
			eligible, err = ownerAllowedTx(ctx, tx, owner.principal, candidates)
			if err != nil {
				return result, err
			}
		}
	}
	var baseRevision int64
	var specHash string
	if revision.Epoch != "" {
		result.Allowed = make([]runspec.NodeID, 0, len(eligible))
		for ref := range eligible {
			result.Allowed = append(result.Allowed, ref.NodeID)
		}
		slices.Sort(result.Allowed)
		cursor := ownerRowsCursor{
			scope: ownerRowsScope{
				storeEpoch: t.s.ownerSnapshotEpoch, runEpoch: revision.Epoch, team: t.team, runID: runID,
				authority: authority, generation: c.Binding.Generation, topology: revision.topology,
			},
			revision: revision.Number, allowed: result.Allowed,
		}
		scope := &cursor.scope
		err := tx.QueryRowContext(ctx, `SELECT spec_hash,plan_hash,status,state_seq,state_digest,cancel_requested_at,cancel_reason
			FROM runs INDEXED BY idx_runs_owner_snapshot_version WHERE team=? AND id=?`, t.team, runID).
			Scan(&scope.spec, &scope.plan, &scope.state, &scope.stateSeq, &scope.stateDigest, &scope.cancelAt, &scope.cancelReason)
		if err != nil {
			return result, err
		}
		specHash = scope.spec
		scopeDigest, version := cursor.version()
		result.Version = version
		baseRevision, result.Delta = ownerRowsBase(after, scopeDigest, revision.Number)
	}
	if result.Version != "" && result.Version == after {
		result.Delta = false
		if hold && c.Unit == capability.UnitTrigger {
			result.Snapshot.Nodes, err = readOwnerPlacementWaitRows(ctx, tx, t.team, runID)
		}
	} else {
		if result.Delta {
			result.Snapshot.Nodes, err = readSnapshotNodesTx(ctx, tx, t.team, runID, baseRevision, true)
			if err != nil {
				return result, err
			}
			result.Delta = len(result.Snapshot.Nodes) > 0
		}
		if !result.Delta {
			result.Snapshot.Nodes, err = readSnapshotNodesTx(ctx, tx, t.team, runID, 0, false)
			if err != nil {
				return result, err
			}
		}
		if result.Delta && heldSpec != "" && heldSpec == specHash {
			result.SpecOmitted = heldSpec
		}
		result.Snapshot.Run, err = readRunProjectionTx(ctx, tx, t.team, runID, result.SpecOmitted, result.Delta, decodeRunSpec)
		if err != nil {
			return result, err
		}
		result.Snapshot.Expansions = result.Snapshot.Run.expansions
	}
	if err != nil {
		return result, err
	}
	if c.Unit == capability.UnitTrigger {
		for i := range result.Snapshot.Nodes {
			node := &result.Snapshot.Nodes[i]
			node.OwnerExecution = &runstate.OwnerExecution{Owner: authority, Team: string(t.team), Generation: c.Binding.Generation, Node: node.Ref, NodeGeneration: int64(node.Generation), SpecHash: node.SpecHash, Allowed: eligible[node.Ref]}
		}
	}
	return result, tx.Commit() //nolint:contextcheck // Commit uses the context captured by beginTx.
}

// safety: changes to run metadata require resync because they need not stamp any job.
type ownerRowsScope struct {
	storeEpoch, runEpoch string
	team                 Team
	runID                string
	authority            capability.AuthorityRef
	generation, topology int64
	spec, plan           string
	stateSeq             int64
	stateDigest, state   string
	cancelAt             sql.NullInt64
	cancelReason         string
}

type ownerRowsCursor struct {
	scope    ownerRowsScope
	revision int64
	allowed  []runspec.NodeID
}

func (cursor ownerRowsCursor) version() (string, string) {
	scope := fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%#v", cursor.scope)))
	h := sha256.New()
	for _, id := range cursor.allowed {
		fmt.Fprintf(h, " %q", id)
	}
	return scope, fmt.Sprintf("rows1.%s.%d.%x", scope, cursor.revision, h.Sum(nil))
}

func ownerRowsBase(after, scope string, revision int64) (int64, bool) {
	prefix := "rows1." + scope + "."
	value, ok := strings.CutPrefix(after, prefix)
	if !ok {
		return 0, false
	}
	number, digest, ok := strings.Cut(value, ".")
	if !ok || len(digest) != sha256.Size*2 {
		return 0, false
	}
	base, err := strconv.ParseInt(number, 10, 64)
	return base, err == nil && base >= 0 && base < revision && revision-base <= maxOwnerSnapshotRevisions
}

func readOwnerPlacementCandidates(ctx context.Context, tx *storeTx, team Team, run, ownerPrefix string) (_ []runspec.NodeID, err error) {
	// perf: repeat the partial-index predicate so SQLite can use it for the ready-only branch.
	rows, err := tx.queryContext(ctx, `SELECT node_id FROM nodes
		WHERE team=? AND run_id=? AND status='pending' AND claimed_by IS NULL AND cancel_requested_at IS NULL
		AND (ready_at IS NOT NULL OR group_wait_started_at IS NOT NULL) AND ready_at IS NOT NULL
		UNION ALL SELECT node_id FROM nodes
		WHERE team=? AND run_id=? AND owner_capability_prefix=? AND owner_capability_prefix<>'' AND cancel_requested_at IS NULL`,
		team, run, team, run, ownerPrefix)
	if err != nil {
		return nil, err
	}
	defer closeRowsInto(rows, &err)
	var jobs []runspec.NodeID
	for rows.Next() {
		var id runspec.NodeID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		jobs = append(jobs, id)
	}
	return jobs, rows.Err()
}

func readOwnerPlacementWaitRows(ctx context.Context, tx *storeTx, team Team, id string) (_ []runstate.NodeRow, err error) {
	rows, err := tx.queryContext(ctx, `SELECT node_id,ready_at,queue_started_at,group_wait_started_at,execution_json
		FROM nodes WHERE team=? AND run_id=? AND status='pending' AND claimed_by IS NULL AND cancel_requested_at IS NULL
		AND (ready_at IS NOT NULL OR group_wait_started_at IS NOT NULL)`, team, id)
	if err != nil {
		return nil, err
	}
	defer closeRowsInto(rows, &err)
	var nodes []runstate.NodeRow
	for rows.Next() {
		node := runstate.NodeRow{Ref: runspec.NodeRef{RunID: runspec.RunID(id)}, Status: runstate.StatusPending}
		var ready, queued, group sql.NullInt64
		var raw []byte
		if err := rows.Scan(&node.Ref.NodeID, &ready, &queued, &group, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &node.Execution); err != nil {
			return nil, persistedRunError(err)
		}
		node.ReadyAt, node.QueueStartedAt, node.GroupWaitStartedAt = stateTime(ready), stateTime(queued), stateTime(group)
		nodes = append(nodes, node)
	}
	return nodes, rows.Err()
}
