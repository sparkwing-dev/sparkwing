package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

type materializationRecords interface {
	CopyMaterializedRecords(context.Context, *storeTx, Team, runstate.Actor, runspec.NodeRef, runstate.MaterializeSource) (materializedRecords, error)
}

type materializedRecords struct {
	Output, Manifest *blob.RecordKey
}

func materializeChangeTx(ctx context.Context, tx *storeTx, team Team, change nodeTransition) (nodeTransition, error) {
	if (change.Actor.Kind != runstate.ActorRunHost && change.Actor.Kind != runstate.ActorController) || change.Extra.Materialize == nil || change.Extra.Result != nil {
		return change, authorityError(apierr.BadRequest, "materialization requires a persisted source without a supplied result")
	}
	source := *change.Extra.Materialize
	if err := validateReconcileRequest(ReconcileRequest{Ref: change.Ref, Actor: change.Actor, Policy: source.Kind, Source: &source}); err != nil {
		return change, err
	}

	if err := checkOwnerTx(ctx, tx, team, change.Actor, string(change.Ref.RunID)); err != nil {
		return change, err
	}
	if err := lockReconcileRunsTx(ctx, tx, team, change.Ref, &source); err != nil {
		return change, err
	}
	id := string(change.Ref.RunID)
	var stopped bool
	var specBody, lineageBody []byte
	err := tx.QueryRowContext(ctx, `SELECT finished_at IS NOT NULL OR cancel_requested_at IS NOT NULL,COALESCE(claim_spec_json,spec_json),lineage_json FROM runs WHERE team=? AND id=?`, team, id).Scan(&stopped, &specBody, &lineageBody)
	if errors.Is(err, sql.ErrNoRows) {
		return change, notFound("run", id)
	}
	if err != nil {
		return change, err
	}
	spec, err := decodeClaimSpec(specBody)
	if err != nil {
		return change, err
	}
	var lineage executionLineage
	if len(lineageBody) > 0 {
		if err := json.Unmarshal(lineageBody, &lineage); err != nil {
			return change, persistedRunError(err)
		}
	}
	node, err := readNodeTx(ctx, tx, team, change.Ref)
	if err != nil {
		return change, err
	}
	if stopped || node.CancelRequestedAt != nil {
		return change, holderRefusal()
	}
	if spec != nil && guardRefusal(spec.Resolved.Guards) != "" {
		return change, authorityError(hosterr.IllegalTransition, "guard refused materialization")
	}
	if node.ClaimedBy != "" {
		if err := checkSelfClaimTx(ctx, tx, team, change.Actor, node); err != nil {
			return change, err
		}
	}
	result, err := materializationResultTx(ctx, tx, team, lineage, node, source)
	if err != nil {
		return change, err
	}
	if change.To != "" && change.To != result.Outcome {
		return change, authorityError(hosterr.IllegalTransition, "materialization outcome differs from its persisted source")
	}
	if tx.store.materializations == nil {
		return change, authorityError(hosterr.Unavailable, "transactional materialization records are not configured")
	}
	records, err := tx.store.materializations.CopyMaterializedRecords(ctx, tx, team, change.Actor, change.Ref, source)
	if err != nil {
		return change, err
	}

	if err := checkOwnerTx(ctx, tx, team, change.Actor, string(change.Ref.RunID)); err != nil {
		return change, err
	}
	if node.ClaimedBy != "" {
		if err := checkSelfClaimTx(ctx, tx, team, change.Actor, node); err != nil {
			return change, err
		}
	}
	if source.Kind == runstate.SourceManualRetry {
		var declaration nodewire.JobSpec
		if err := json.Unmarshal(node.Spec, &declaration); err != nil {
			return change, err
		}
		if declaration.Approval != nil && !tx.retryGateGroup {
			if err := materializeRetryDependentsTx(ctx, tx, team, change); err != nil {
				return change, err
			}
		}
	}
	result.OutputRecord, result.ManifestRecord = records.Output, records.Manifest
	change.To, change.Extra.Result = result.Outcome, &result
	return change, nil
}

func checkSelfClaimTx(ctx context.Context, tx *storeTx, team Team, actor runstate.Actor, node runstate.NodeRow) error {
	if node.Status != runstate.StatusPending || node.OwnerCapabilityPrefix != actor.CapabilityPrefix || node.ClaimedBy != actor.Owner.Holder || node.LeaseExpiresAt == nil || !node.LeaseExpiresAt.After(tx.now(ctx)) {
		return holderRefusal()
	}
	chain, err := teamAuthorityChainTx(ctx, tx, team, capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: node.CapabilityPrefix}, true, sameTeam)
	if err != nil {
		return err
	}
	owner, err := teamAuthorityChainTx(ctx, tx, team, actor.Authority, true, sameTeam)
	if err != nil {
		return err
	}
	claim := chain[0].principal.Capability
	if chain[len(chain)-1].principal.Authority != owner[len(owner)-1].principal.Authority || claim.Subject != owner[0].principal.Capability.Subject || runspec.RunID(claim.Binding.RunID) != node.Ref.RunID || runspec.NodeID(claim.Binding.NodeID) != node.Ref.NodeID || runspec.ClaimGeneration(claim.Binding.Generation) != node.Generation || claim.Binding.Holder != node.ClaimedBy {
		return holderRefusal()
	}
	return nil
}

func materializationResultTx(ctx context.Context, tx *storeTx, team Team, lineage executionLineage, target runstate.NodeRow, source runstate.MaterializeSource) (runstate.NodeResult, error) {
	ref, err := materializationRef(team, source)
	if err != nil {
		return runstate.NodeResult{}, err
	}
	if source.Kind == runstate.SourceResume && ref != target.Ref {
		return runstate.NodeResult{}, holderRefusal()
	}
	if source.Kind == runstate.SourceManualRetry && (ref.RunID != runspec.RunID(lineage.RetryOf) || ref.NodeID != target.Ref.NodeID) {
		return runstate.NodeResult{}, holderRefusal()
	}
	node, err := readNodeTx(ctx, tx, team, ref)
	if err != nil {
		if ref != target.Ref && errors.Is(err, ErrNotFound) {
			return runstate.NodeResult{}, blob.ErrNotFound
		}
		return runstate.NodeResult{}, err
	}
	if source.Kind == runstate.SourceManualRetry {
		if lineage.Retry == nil || lineage.Retry.Mode != "failed" {
			return runstate.NodeResult{}, holderRefusal()
		}
		selected, ok := lineage.Retry.Results[string(target.Ref.NodeID)]
		if !ok || selected.Ref != ref || selected.StateSeq != node.StateSeq {
			return runstate.NodeResult{}, holderRefusal()
		}
	}
	if node.Status != runstate.StatusDone || node.SpecHash == "" || node.SpecHash != target.SpecHash {
		return runstate.NodeResult{}, authorityError(hosterr.IllegalTransition, "materialization source is not a matching terminal attempt")
	}
	if source.Result != nil {
		if node.StateSeq != source.Result.StateSeq {
			return runstate.NodeResult{}, authorityError(hosterr.IllegalTransition, "materialized result fence does not match")
		}
	} else if node.Generation != runspec.ClaimGeneration(source.Source.Generation) || node.Attempt != runspec.AttemptOrdinal(source.Source.Attempt) {
		return runstate.NodeResult{}, authorityError(hosterr.IllegalTransition, "source attempt fence does not match")
	}
	if source.Kind == runstate.SourceManualRetry && !slices.Contains([]runstate.NodeState{runstate.NodeSuccess, runstate.NodeMemoized}, node.Outcome) {
		return runstate.NodeResult{}, authorityError(hosterr.IllegalTransition, "manual retry must execute an unsuccessful source")
	}
	if source.Result == nil {
		var attemptOutcome runstate.NodeState
		var finished sql.NullInt64
		err = tx.QueryRowContext(ctx, `SELECT outcome,finished_at FROM node_attempts WHERE team=? AND run_id=? AND node_id=? AND attempt=? AND generation=?`, team, ref.RunID, ref.NodeID, source.Source.Attempt, source.Source.Generation).Scan(&attemptOutcome, &finished)
		if err != nil {
			return runstate.NodeResult{}, err
		}
		if !finished.Valid || attemptOutcome != node.Outcome {
			return runstate.NodeResult{}, authorityError(hosterr.IllegalTransition, "source attempt and job outcome disagree")
		}
	}
	return readStoredNodeResultTx(ctx, tx, team, node)
}

func readStoredNodeResultTx(ctx context.Context, tx *storeTx, team Team, node runstate.NodeRow) (runstate.NodeResult, error) {
	ref := node.Ref
	result := runstate.NodeResult{Outcome: node.Outcome}
	var failure []byte
	err := tx.QueryRowContext(ctx, `SELECT failure_reason,error,exit_code,failure_json FROM nodes WHERE team=? AND run_id=? AND node_id=?`, team, ref.RunID, ref.NodeID).Scan(&result.Reason, &result.MaskedError, &result.ExitCode, &failure)
	if err == nil && len(failure) > 0 && node.Outcome == runstate.NodeFailed {
		err = json.Unmarshal(failure, &result.Failure)
		if err == nil && result.Failure == nil {
			err = authorityError(hosterr.IntegrityFailure, "materialized failure is null")
		}
		if err == nil {
			err = validateRecordedFailure(ref, result.Failure)
		}
	}
	return result, err
}

func materializationRef(team Team, source runstate.MaterializeSource) (runspec.NodeRef, error) {
	if source.Result != nil {
		result := source.Result
		if source.Source != (runspec.AttemptIdentity{}) || result.Ref.RunID == "" || result.Ref.NodeID == "" || result.StateSeq <= 0 {
			return runspec.NodeRef{}, authorityError(apierr.BadRequest, "invalid materialized result identity")
		}
		return result.Ref, nil
	}
	if source.Source.Team != string(team) || source.Source.RunID == "" || source.Source.NodeID == "" || source.Source.Generation <= 0 || source.Source.Attempt <= 0 {
		return runspec.NodeRef{}, authorityError(apierr.BadRequest, "invalid materialization source identity")
	}
	return runspec.NodeRef{RunID: runspec.RunID(source.Source.RunID), NodeID: runspec.NodeID(source.Source.NodeID)}, nil
}
