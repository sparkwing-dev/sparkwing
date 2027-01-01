package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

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
// is failed at open.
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
			if err := json.Unmarshal(lineage, &stored); err != nil {
				return errors.Join(fmt.Errorf("decode lineage of run %s: %w; the store was not opened. Start the version that saved the run, cancel it with sparkwing runs cancel --run %s, then start this version", run.RunID, err, run.RunID), rows.Close())
			}
			if stored.Retry.Mode == "failed" {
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
			return fmt.Errorf("fail saved retry %s of only the failed jobs: %w; the store was not opened. Start the version that saved the retry, cancel it with sparkwing runs cancel --run %s, then start this version", run.RunID, err, run.RunID)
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
	now := tx.now(ctx)
	if err := cancelRunNodesTx(ctx, tx, team, runID, actor, run.CancelReason, now); err != nil {
		return err
	}
	var claims int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM nodes WHERE team=? AND run_id=? AND status<>'done' AND claimed_by IS NOT NULL`, team, runID).Scan(&claims); err != nil {
		return err
	}
	trigger := "failed"
	if claims == 0 {
		trigger = "done"
		if _, err := transitionRunTx(ctx, tx, team, runstate.RunTransition{RunID: runspec.RunID(runID), To: runstate.RunFailed, Actor: actor, Cause: runRetryUnavailable, Reason: string(runRetryUnavailable), MaskedError: partialRetryUnavailable + "; this run was stopped. " + retryAllJobsAdvice}); err != nil {
			return err
		}
	}
	if _, err := tx.execContext(ctx, `UPDATE triggers SET status=?,finished_at=?,claimed_by=NULL,capability_prefix='',claim_principal='',claimed_at=NULL,lease_expires_at=NULL WHERE team=? AND id=?`, trigger, now.UnixNano(), team, runID); err != nil {
		return err
	}
	if err := retireClaimContextTx(ctx, tx, team, UnitRef{Kind: capability.UnitTrigger, RunID: runspec.RunID(runID)}); err != nil {
		return err
	}
	return endUnstartedBillingTx(ctx, tx, team, runID, nil)
}
