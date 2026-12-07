package store

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"slices"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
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
		if (change.Cause == runstate.CauseAward || change.Cause == runstate.CauseStart || change.Cause == runstate.CauseReport) && tx.dialect == DialectPostgres && !tx.store.fullSchedulingValidation {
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
	reuse := &retryReuse{missed: map[string]bool{}}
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
		reused, deferred, err := reuseReleasedRetryJobsTx(ctx, tx, team, snapshot, decision, *actor, reuse)
		if err != nil {
			return err
		}
		if reused {
			continue
		}
		changed := false
		for _, node := range decision.Nodes {
			if deferred[node.NodeID] {
				continue
			}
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

// safety: reuse is probed when a selected job is released, as the run host does, so no job reuses a result
// while a job it needs runs again. The probe reads result bytes and locks the source run, which a claim or
// completion cannot do once it holds the ledger; such jobs stay pending for the controller sweep.
func reuseReleasedRetryJobsTx(ctx context.Context, tx *storeTx, team Team, snapshot schedulingSnapshot, decision ScheduleDecision, actor runstate.Actor, state *retryReuse) (bool, map[string]bool, error) {
	if snapshot.retry == nil || snapshot.cancelled {
		return false, nil, nil
	}
	probe := tx.blobIO != nil && !tx.ledgerLocked
	deferred := map[string]bool{}
	var released []runspec.NodeID
	for _, node := range decision.Nodes {
		if _, ok := snapshot.retry.Results[node.NodeID]; !ok || state.missed[node.NodeID] || node.Kind != DecisionReady && node.Kind != DecisionApproval {
			continue
		}
		if !probe {
			deferred[node.NodeID] = true
			continue
		}
		released = append(released, runspec.NodeID(node.NodeID))
	}
	if len(released) == 0 {
		return false, deferred, nil
	}
	// safety: a deferred read restarts the transaction and discards reuse made in it, so every waiting
	// job's reads are gathered first; otherwise each dependency level costs a read round.
	if !state.prefetched {
		if err := prefetchRetryReadsTx(ctx, tx, team, snapshot.nodes, snapshot.retry, actor); err != nil {
			return false, nil, err
		}
		state.prefetched = true
	}
	reused := false
	for _, id := range released {
		ok, err := reuseRetryJobTx(ctx, tx, team, runspec.NodeRef{RunID: runspec.RunID(snapshot.id), NodeID: id}, actor, snapshot.retry.Results[string(id)])
		if err != nil {
			return false, nil, err
		}
		state.missed[string(id)] = !ok
		reused = reused || ok
	}
	return reused, deferred, nil
}

type retryReuse struct {
	missed     map[string]bool
	prefetched bool
}

func prefetchRetryReadsTx(ctx context.Context, tx *storeTx, team Team, nodes []runstate.NodeRow, retry *runstate.RetrySelection, actor runstate.Actor) error {
	var pending error
	for _, node := range nodes {
		selected, ok := retry.Results[string(node.Ref.NodeID)]
		if !ok || node.Status != runstate.StatusPending || node.ReadyAt != nil || node.ClaimedBy != "" {
			continue
		}
		trial, err := savepointTx(ctx, tx, "retry_reuse_reads")
		if err != nil {
			return err
		}
		source := runstate.MaterializeSource{Kind: runstate.SourceManualRetry, Result: &selected}
		_, err = tryMaterializationTx(ctx, tx, team, ReconcileRequest{Ref: node.Ref, Actor: actor, Policy: source.Kind, Source: &source})
		if errors.Is(err, errBlobIOPending) {
			pending = err
		}
		if err := trial.rollback(ctx, tx); err != nil {
			return err
		}
		if err := trial.release(ctx, tx); err != nil {
			return err
		}
	}
	return pending
}

// safety: a refused source runs the job again; it never takes the refused result, and failing the job
// would leave the user to retry the whole plan.
func reuseRetryJobTx(ctx context.Context, tx *storeTx, team Team, ref runspec.NodeRef, actor runstate.Actor, selected runstate.MaterializedResultSource) (bool, error) {
	attempt, err := savepointTx(ctx, tx, "retry_reuse")
	if err != nil {
		return false, err
	}
	source := runstate.MaterializeSource{Kind: runstate.SourceManualRetry, Result: &selected}
	reused, err := tryMaterializationTx(ctx, tx, team, ReconcileRequest{Ref: ref, Actor: actor, Policy: source.Kind, Source: &source})
	if err != nil {
		if !reuseRefused(err) {
			return false, err
		}
		slog.Warn("retry cannot reuse the source result; the job runs again", "team", team, "run", ref.RunID, "job", ref.NodeID, "source_run", selected.Ref.RunID, "err", err)
		if rollback := attempt.rollback(ctx, tx); rollback != nil {
			return false, errors.Join(err, rollback)
		}
		reused = false
	}
	return reused, attempt.release(ctx, tx)
}

// safety: only a verdict on the source is permanent; if any cause is transient, such as an unavailable
// reader, a deadline or a database error, the sweep must retry rather than run a successful job again.
func reuseRefused(err error) bool {
	switch cause := err.(type) { //nolint:errorlint // Each joined cause is judged; As would hide a transient one.
	case interface{ Unwrap() []error }:
		causes := cause.Unwrap()
		return len(causes) > 0 && !slices.ContainsFunc(causes, func(err error) bool { return !reuseRefused(err) })
	case *ErrIllegalTransition:
		return true
	case *apierr.Error:
		return slices.Contains([]apierr.Code{hosterr.IllegalTransition, apierr.BadRequest, hosterr.Forbidden, hosterr.IntegrityFailure, hosterr.SpecDrift}, cause.Code)
	case interface{ Unwrap() error }:
		return reuseRefused(cause.Unwrap())
	default:
		return err == blob.ErrDigestNotReadable //nolint:errorlint // Wrapped causes are unwrapped above.
	}
}
