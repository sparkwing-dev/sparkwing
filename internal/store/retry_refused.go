package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

const (
	partialRetryUnavailable = "retrying only the failed jobs of a run is not available in this version"
	retryAllJobsAdvice      = "Retry all jobs with sparkwing runs retry --all-jobs"
)

const runRetryUnavailable runstate.RunCause = "retry_unavailable"

// safety: an unfinished retry saved as rerunning only its failed jobs would run all of them, so it
// is failed at open. A run that cannot be failed here is logged, so that it never blocks the open.
func (o *Operator) failSavedPartialRetries(ctx context.Context) error {
	var saved []ControllerRun
	err := o.s.inTx(ctx, func(tx *storeTx) error {
		saved = saved[:0]
		rows, err := tx.queryContext(ctx, `SELECT team,id,lineage_json FROM runs WHERE status IN ('pending','running') AND retry_of<>''`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var run ControllerRun
			var lineage []byte
			if err := rows.Scan(&run.Team, &run.RunID, &lineage); err != nil {
				return errors.Join(err, rows.Close())
			}
			var stored struct {
				Retry struct {
					Mode string `json:"mode"`
				} `json:"retry"`
			}
			if json.Unmarshal(lineage, &stored) == nil && stored.Retry.Mode == "failed" {
				saved = append(saved, run)
			}
		}
		return errors.Join(rows.Err(), rows.Close())
	})
	if err != nil {
		return fmt.Errorf("read unfinished retries: %w", err)
	}
	for _, run := range saved {
		if err := o.s.inTx(ctx, func(tx *storeTx) error { return failPartialRetryTx(ctx, tx, run.Team, run.RunID) }); err != nil {
			slog.Warn("could not fail a saved retry of only the failed jobs", "team", run.Team, "run", run.RunID, "error", err)
		}
	}
	return nil
}

func failPartialRetryTx(ctx context.Context, tx *storeTx, team Team, runID string) error {
	if err := lockStateRunTx(ctx, tx, team, runID); err != nil {
		return err
	}
	run, err := readRunTx(ctx, tx, team, runID)
	if err != nil || run.FinishedAt != nil {
		return err
	}
	actor := runstate.Actor{Kind: runstate.ActorReaper, Owner: runstate.OwnerLeaseRef{Kind: runstate.OwnerController}}
	if _, err := transitionRunTx(ctx, tx, team, runstate.RunTransition{RunID: runspec.RunID(runID), To: runstate.RunFailed, Actor: actor, Cause: runRetryUnavailable, Reason: string(runRetryUnavailable), MaskedError: partialRetryUnavailable + "; this run was stopped. " + retryAllJobsAdvice}); err != nil {
		return err
	}
	if _, err := tx.execContext(ctx, `UPDATE triggers SET status='done',finished_at=?,claimed_by=NULL,capability_prefix='',claim_principal='',claimed_at=NULL,lease_expires_at=NULL WHERE team=? AND id=?`, tx.now(ctx).UnixNano(), team, runID); err != nil {
		return err
	}
	if err := retireClaimContextTx(ctx, tx, team, UnitRef{Kind: capability.UnitTrigger, RunID: runspec.RunID(runID)}); err != nil {
		return err
	}
	return endUnstartedBillingTx(ctx, tx, team, runID, nil)
}
