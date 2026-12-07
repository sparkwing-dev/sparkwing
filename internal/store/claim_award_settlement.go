package store

import (
	"context"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

// safety: compares the declaration with the hash stored on its row. Paired edits can pass, as can extra
// or missing rows. The bounded path trusts award_can_skip_idle_graph from claim_spec_json. Full checks
// catch persistent drift when they run. The bounded path is enabled only by SPARKWING_BOUNDED_SCHEDULING=1.
func validateTouchedScheduleDeclaration(row runstate.NodeRow) error {
	var job nodewire.JobSpec
	if err := decodeScheduleDeclaration(row.Spec, &job); err != nil {
		return err
	}
	hash, err := runspec.CanonicalHash(job)
	if err != nil {
		return err
	}
	if job.ID != string(row.Ref.NodeID) || string(hash) != row.SpecHash || job.Approval != nil || len(job.Closures.Generate) != 0 || row.Expansion != runstate.ExpansionAbsent {
		return authorityError(hosterr.IntegrityFailure, "job declaration or expansion differs from its stored scheduling facts")
	}
	return validateScheduleState(row)
}

// safety: an awarded or started job is nonterminal. A report needs a separate nonterminal witness.
// With no approvals, generators, cancellations or unreleased jobs, the graph cannot produce a decision.
func settleIdleControllerJobTx(ctx context.Context, tx *storeTx, team Team, ref runspec.NodeRef, actor *runstate.Actor, report bool, appliedRow *runstate.NodeRow) (bool, error) {
	if actor == nil {
		return false, tx.err
	}
	runID := string(ref.RunID)
	var raw []byte
	var scheduled, active, candidates, unfinished bool
	if err := tx.QueryRowContext(ctx, `SELECT claim_spec_json,`+controllerRunScheduling+`,cancel_requested_at IS NULL AND finished_at IS NULL,
 EXISTS(SELECT 1 FROM nodes WHERE team=? AND run_id=? AND
 ((status='pending' AND (claimed_by IS NULL OR claimed_by='') AND ready_at IS NULL) OR (status<>'done' AND cancel_requested_at IS NOT NULL))),
 NOT ? OR EXISTS(SELECT 1 FROM nodes WHERE team=? AND run_id=? AND status<>'done')
 FROM runs r WHERE team=? AND id=?`, team, runID, report, team, runID, team, runID).Scan(&raw, &scheduled, &active, &candidates, &unfinished); err != nil {
		return false, err
	}
	if !scheduled {
		return true, nil
	}
	if !active || candidates || !unfinished {
		return false, nil
	}
	spec, err := decodeClaimSpec(raw)
	if err != nil || spec == nil || !spec.AwardCanSkipIdleGraph || guardRefusal(spec.Resolved.Guards) != "" {
		return false, err
	}
	// safety: this transaction still holds the run and job locks and its report cannot rewrite
	// declaration bytes. Reuse the row returned by the successful state transition.
	if appliedRow == nil {
		row, err := readNodeTx(ctx, tx, team, ref)
		if err != nil {
			return true, err
		}
		appliedRow = &row
	}
	if err := validateTouchedScheduleDeclaration(*appliedRow); err != nil {
		return true, err
	}
	binding := runstate.CapacityBinding{RunID: runID, Generation: int64(actor.Owner.Generation)}
	result, err := (&Tenant{s: tx.store, team: team}).admitWorkTx(ctx, tx, binding, *actor, func() (*claimSpec, error) { return spec, nil })
	if err != nil {
		return true, err
	}
	if result.Kind == runstate.AcquireSkipped || result.Kind == runstate.AcquireFailed {
		return true, settleAdmissionTx(ctx, tx, team, binding, *actor, result)
	}
	return true, nil
}
