package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

func transitionNodeTx(ctx context.Context, tx *storeTx, team Team, change nodeTransition) (runstate.Applied, error) {
	if err := prepareStateActorTx(ctx, tx, team, string(change.Ref.RunID), change.Actor); err != nil {
		return runstate.Applied{}, err
	}
	runID := string(change.Ref.RunID)
	owner, err := lockControllerCapacityTx(ctx, tx, team, runID)
	if err != nil {
		return runstate.Applied{}, err
	}
	var appliedRow *runstate.NodeRow
	if tx.dialect == DialectPostgres && (change.Cause == runstate.CauseReport || change.Cause == runstate.CauseStart) {
		appliedRow = new(runstate.NodeRow)
	}
	applied, err := transitionNodeStateWithRowTx(ctx, tx, team, change, appliedRow)
	if err != nil {
		return runstate.Applied{}, err
	}
	if !applied.Replayed && !applied.Waiting {
		now := tx.now(ctx)
		if (change.Cause == runstate.CauseAward || change.Cause == runstate.CauseStart || change.Cause == runstate.CauseReport) && tx.dialect == DialectPostgres && tx.store.boundedScheduling {
			handled, err := settleIdleControllerJobTx(ctx, tx, team, change.Ref, owner, change.Cause == runstate.CauseReport, appliedRow)
			if handled || err != nil {
				return applied, err
			}
		}
		if tx.dialect == DialectSQLite {
			// safety: the SQLite writer snapshot excludes other writers, and a job transition
			// cannot change the run's dispatch, intake mode, accepted generation or seal.
			err = settleControllerOwnerTx(ctx, tx, team, runID, now, owner)
		} else {
			err = settleControllerTx(ctx, tx, team, runID, now)
		}
		if err != nil {
			return runstate.Applied{}, err
		}
	}
	return applied, nil
}

// Completion can settle billing before the controller schedules again. Lock
// every run that admission can affect before that settlement takes the ledger.
func lockControllerCapacityTx(ctx context.Context, tx *storeTx, team Team, runID string) (*runstate.Actor, error) {
	actor, err := controllerOwnerTx(ctx, tx, team, runID)
	if err != nil || actor == nil {
		return nil, err
	}
	keys, _, err := capacityDeclarationsTx(ctx, tx, team, runstate.CapacityBinding{RunID: runID}, *actor, claimSpecLoader(ctx, tx, team, runID))
	if err != nil {
		return nil, err
	}
	return actor, lockCapacityWorkTx(ctx, tx, team, keys, runspec.NodeRef{RunID: runspec.RunID(runID)}, false)
}

func controllerOwnerTx(ctx context.Context, tx *storeTx, team Team, runID string) (*runstate.Actor, error) {
	scheduled, err := controllerSchedulingTx(ctx, tx, team, runID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFound("run", runID)
	}
	if err != nil || !scheduled {
		return nil, err
	}
	actor := controllerActor(runID)
	return &actor, nil
}

func settleControllerTx(ctx context.Context, tx *storeTx, team Team, runID string, now time.Time) error {
	actor, err := controllerOwnerTx(ctx, tx, team, runID)
	if err != nil {
		return err
	}
	return settleControllerOwnerTx(ctx, tx, team, runID, now, actor)
}

func settleControllerOwnerTx(ctx context.Context, tx *storeTx, team Team, runID string, now time.Time, actor *runstate.Actor) error {
	if actor == nil {
		return tx.err
	}
	for {
		snapshot, err := readSchedulingSnapshotTx(ctx, tx, team, runID)
		if err != nil {
			return err
		}
		if snapshot.finished {
			return nil
		}
		pass := quiescencePassFrom(ctx)
		if snapshot.cancelled || snapshot.spec == nil {
			pass.retryNextTick()
		}
		if !snapshot.cancelled && snapshot.spec != nil {
			result, err := (&Tenant{s: tx.store, team: team}).admitWorkTx(ctx, tx, runstate.CapacityBinding{RunID: runID, Generation: int64(actor.Owner.Generation)}, *actor, func() (*claimSpec, error) { return snapshot.spec, nil })
			if err != nil {
				return err
			}
			if result.Kind == runstate.AcquireSkipped || result.Kind == runstate.AcquireFailed {
				return settleAdmissionTx(ctx, tx, team, runstate.CapacityBinding{RunID: runID}, *actor, result)
			}
		}
		graph, err := snapshot.Scheduling()
		if err != nil {
			return err
		}
		decision := Decide(graph)
		if pass != nil && (len(decision.Nodes) > 0 || decision.Outcome != "") {
			pass.decisions = true
		}
		changed := false
		for _, node := range decision.Nodes {
			change := nodeTransition{Ref: runspec.NodeRef{RunID: runspec.RunID(runID), NodeID: runspec.NodeID(node.NodeID)}, Actor: *actor}
			switch node.Kind {
			case DecisionExpand:
				permission, err := releaseEvaluationTx(ctx, tx, team, change.Ref, *actor)
				if err != nil {
					return err
				}
				if permission.Waiting {
					continue
				}
				_, err = tx.execContext(ctx, `INSERT INTO eval_units(team,run_id,source_node_id,source_generation,status) VALUES (?,?,?,?,'pending') ON CONFLICT(team,run_id,source_node_id,source_generation) DO NOTHING`, team, runID, node.NodeID, node.Generation)
				if err != nil {
					return err
				}
				continue
			case DecisionReady:
				change.To, change.Cause = runstate.NodeReady, runstate.CauseRelease
			case DecisionApproval:
				handled, settled, err := scheduleApprovalEvaluationTx(ctx, tx, team, change.Ref, *actor)
				if err != nil {
					return err
				}
				if handled {
					changed = changed || settled
					continue
				}
				change.To, change.Cause = runstate.NodeApprovalPending, runstate.CauseApprovalOpen
			case DecisionTerminal:
				change.To, change.Cause = runstate.NodeState(node.Outcome), causeDependency
				change.Extra.Result = &runstate.NodeResult{Outcome: change.To, Reason: node.Reason}
			case DecisionCancelHolder:
				change.To, change.Cause = runstate.NodeCancelled, causeCancel
			default:
				return errors.New("unknown scheduling decision")
			}
			applied, err := transitionNodeStateTx(ctx, tx, team, change)
			if err != nil {
				return err
			}
			changed = changed || !applied.Replayed && !applied.Waiting
		}
		if decision.Outcome != "" {
			_, err = transitionRunTx(ctx, tx, team, runstate.RunTransition{RunID: runspec.RunID(runID), To: runstate.RunState(decision.Outcome), Actor: *actor, Cause: runstate.RunFinish, Reason: decision.Reason})
			return err
		}
		if !changed {
			return nil
		}
	}
}
