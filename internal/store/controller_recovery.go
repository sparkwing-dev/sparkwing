package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

// ControllerRun identifies a visited run and carries its tenant into the next operation.
type ControllerRun struct {
	Team  Team
	RunID string
}

// safety: this horizon bounds how long a controller-run reservation outlives the controller.
// Reconciliation renews capacity subject to the current lease ceilings.
const controllerOwnedHorizon = time.Minute

// controllerActor is the actor for the controller's own transitions on runID; the single active controller (the
// store's advisory lock and write epoch) is its authority, so it carries no fence.
func controllerActor(runID string) runstate.Actor {
	return runstate.Actor{Kind: runstate.ActorController, Owner: runstate.OwnerLeaseRef{Kind: runstate.OwnerController, EvalFence: runspec.EvalFence{RunID: runspec.RunID(runID)}}}
}

const controllerRunOwnership = `r.dispatch='controller' AND r.plan_accepted_generation>0`

const controllerRunScheduling = controllerRunOwnership + ` AND r.intake_mode='execute' AND r.sealed_at IS NOT NULL`

const controllerRunActive = controllerRunScheduling + ` AND r.status IN ('pending','running')`

// perf: idx_runs_live serves controllerRunActive's status term. On SQLite the unary plus keeps the id range and
// order off the primary key, which would otherwise walk every run in id order; PostgreSQL has no unary plus on text.
const controllerRunsPageSQLite = `SELECT r.team,r.id FROM runs r WHERE ` + controllerRunActive + ` AND +r.id>? ORDER BY +r.id LIMIT ?`

const controllerRunsPagePostgres = `SELECT r.team,r.id FROM runs r WHERE ` + controllerRunActive + ` AND r.id>? ORDER BY r.id LIMIT ?`

func (o *Operator) controllerRunsPage() string {
	if o.s.dialect == DialectPostgres {
		return controllerRunsPagePostgres
	}
	return controllerRunsPageSQLite
}

func controllerOwnershipTx(ctx context.Context, tx *storeTx, team Team, runID string) (bool, error) {
	var owned bool
	err := tx.QueryRowContext(ctx, `SELECT `+controllerRunOwnership+` AND r.intake_mode='execute' FROM runs r WHERE team=? AND id=?`, team, runID).Scan(&owned)
	return owned, err
}

func controllerSchedulingTx(ctx context.Context, tx *storeTx, team Team, runID string) (bool, error) {
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT `+controllerRunScheduling+` FROM runs r WHERE team=? AND id=?`, team, runID).Scan(&active)
	return active, err
}

// ReconcileControllerRuns resumes settlement of controller-owned runs and renews their capacity.
// Pages use the last returned RunID as after; an empty page ends the sweep.
// Each visited run commits separately. A run that fails stays in the page and its
// failure joins the returned error, so one bad run never hides the runs after it.
// The next sweep starts with an empty cursor to revisit runs still awaiting work.
func (o *Operator) ReconcileControllerRuns(ctx context.Context, after string, limit int) ([]ControllerRun, error) {
	if limit <= 0 {
		return nil, errors.New("controller reconciliation limit must be positive")
	}
	var targets []ControllerRun
	err := o.s.inTx(ctx, func(tx *storeTx) error {
		targets = targets[:0]
		rows, err := tx.queryContext(ctx, o.controllerRunsPage(), after, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var ref ControllerRun
			if err := rows.Scan(&ref.Team, &ref.RunID); err != nil {
				return err
			}
			targets = append(targets, ref)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	var visited []ControllerRun
	var failures error
	for _, ref := range targets {
		if err := ctx.Err(); err != nil {
			return visited, errors.Join(failures, err)
		}
		err := o.s.inBlobTx(ctx, func(tx *storeTx) error {
			if err := lockStateRunTx(ctx, tx, ref.Team, ref.RunID); err != nil {
				return err
			}
			var active bool
			if err := tx.QueryRowContext(ctx, `SELECT `+controllerRunActive+` FROM runs r WHERE team=? AND id=?`, ref.Team, ref.RunID).Scan(&active); err != nil {
				return err
			}
			if !active {
				return nil
			}
			run, err := readRunTx(ctx, tx, ref.Team, ref.RunID)
			if err != nil {
				return err
			}
			actor := controllerActor(ref.RunID)
			if run.State == runstate.RunPending && run.CancelRequestedAt == nil {
				if _, err := transitionRunTx(ctx, tx, ref.Team, runstate.RunTransition{RunID: runspec.RunID(ref.RunID), To: runstate.RunRunning, Actor: actor, Cause: runstate.RunStart}); err != nil {
					return err
				}
			}
			if err := settleControllerTx(ctx, tx, ref.Team, ref.RunID, tx.now(ctx)); err != nil {
				return err
			}
			return renewCapacityTx(ctx, tx, ref.Team, ref.RunID, "", tx.now(ctx).Add(controllerOwnedHorizon))
		})
		if err != nil {
			failures = errors.Join(failures, fmt.Errorf("reconcile run %s/%s: %w", ref.Team, ref.RunID, err))
		}
		visited = append(visited, ref)
	}
	return visited, failures
}
