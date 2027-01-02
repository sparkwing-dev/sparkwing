package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func readRunTx(ctx context.Context, tx *storeTx, team Team, id string) (RunRow, error) {
	return readRunProjectionTx(ctx, tx, team, id, "", false, decodeRunSpec)
}

type runSpecDecoder func(*Store, Team, string, []byte, *runspec.Spec) error

func readRunProjectionTx(ctx context.Context, tx *storeTx, team Team, id, heldSpec string, omitPlan bool, decodeSpec runSpecDecoder) (RunRow, error) {
	v := RunRow{Team: team, Execution: runstate.Execution{ID: id}}
	var request, spec, lineage, actor, plan []byte
	var cancel, start, finish sql.NullInt64
	var created int64
	var controller bool
	var execution executionLineage
	specColumn, planColumn := "spec_json", "plan_json"
	args := make([]any, 0, 3)
	if heldSpec != "" {
		specColumn = "CASE WHEN spec_hash=? THEN NULL ELSE spec_json END"
		args = append(args, heldSpec)
	}
	if omitPlan {
		planColumn = "NULL"
	}
	args = append(args, team, id)
	err := tx.QueryRowContext(ctx, `SELECT number,pipeline,status,request_json,`+specColumn+`,lineage_json,`+planColumn+`,plan_hash,dispatch,cancel_requested_at,cancel_reason,started_at,finished_at,state_seq,state_digest,state_actor,created_at,code_name,code_name_unknown,`+controllerRunOwnership+` FROM runs r WHERE team=? AND id=?`, args...).Scan(&v.Number, &v.Pipeline, &v.State, &request, &spec, &lineage, &plan, &v.PlanHash, &v.Dispatch, &cancel, &v.CancelReason, &start, &finish, &v.StateSeq, &v.StateDigest, &actor, &created, &v.CodeName, &v.CodeNameUnknown, &controller)
	if errors.Is(err, sql.ErrNoRows) {
		return v, notFound("run", id)
	}
	if err != nil {
		return v, err
	}
	if len(request) > 0 {
		if err := decodeRunRequest(tx.store, team, id, request, &v.Request); err != nil {
			if !tx.listing || !runArgumentsUnreadable(err) {
				return v, persistedRunError(err)
			}
			v.argumentsUnavailable = true
		}
	}
	if len(spec) > 0 && string(spec) != "null" {
		v.Spec = new(runspec.Spec)
		if err := decodeSpec(tx.store, team, id, spec, v.Spec); err != nil {
			if !tx.listing || !runArgumentsUnreadable(err) {
				return v, persistedRunError(err)
			}
			v.argumentsUnavailable = true
		}
	}
	for _, item := range []struct {
		raw []byte
		dst any
	}{{lineage, &execution}, {actor, &v.StateActor}} {
		if len(item.raw) > 0 {
			if err := json.Unmarshal(item.raw, item.dst); err != nil {
				return v, persistedRunError(err)
			}
		}
	}
	var unavailable bool
	v.expansions, unavailable, err = readAcceptedExpansionsTx(ctx, tx, team, id)
	if err != nil {
		return v, err
	}
	v.argumentsUnavailable = v.argumentsUnavailable || unavailable
	v.Lineage, v.Retry = execution.Lineage, execution.Retry
	v.admission = execution.admissionIdentity
	v.Plan, err = decodeArgumentBody(tx.store, team, id, planArgumentsScope, plan)
	if err != nil {
		if !tx.listing || !runArgumentsUnreadable(err) {
			return v, err
		}
		v.argumentsUnavailable = true
	}
	v.CreatedAt = time.Unix(0, created).UTC()
	v.CancelRequestedAt, v.StartedAt, v.FinishedAt = stateTime(cancel), stateTime(start), stateTime(finish)
	if v.Request.Request.Mode == runspec.IntakePublish {
		return v, nil
	}
	if controller {
		owner := controllerActor(id).Owner
		v.Owner = &owner
	} else {
		owner := runstate.OwnerLeaseRef{Kind: runstate.OwnerTrigger, EvalFence: runspec.EvalFence{RunID: runspec.RunID(id)}}
		err = tx.QueryRowContext(ctx, `SELECT COALESCE(claimed_by,''),generation FROM triggers WHERE team=? AND id=?`, team, id).Scan(&owner.Holder, &owner.Generation)
		if err == nil {
			v.Owner = &owner
		} else if !errors.Is(err, sql.ErrNoRows) {
			return v, err
		}
	}
	return v, nil
}

func readClaimRunDocumentsTx(ctx context.Context, tx *storeTx, team Team, id, awardPrefix string) (ClaimRunDocuments, error) {
	var docs ClaimRunDocuments
	var request, spec, plan []byte
	var requestHash, specHash string
	var sealedAt, cancel, finish sql.NullInt64
	var acceptedGen int64
	err := tx.QueryRowContext(ctx, `SELECT request_json,spec_json,plan_json,plan_hash,request_hash,spec_hash,sealed_at,plan_accepted_generation,cancel_requested_at,finished_at FROM runs WHERE team=? AND id=?`, team, id).
		Scan(&request, &spec, &plan, &docs.PlanHash, &requestHash, &specHash, &sealedAt, &acceptedGen, &cancel, &finish)
	if errors.Is(err, sql.ErrNoRows) {
		return docs, notFound("run", id)
	}
	if err != nil {
		return docs, err
	}
	if len(request) > 0 {
		if err := decodeRunRequest(tx.store, team, id, request, &docs.Request); err != nil {
			return docs, persistedRunError(err)
		}
	}
	if len(spec) > 0 && string(spec) != "null" {
		docs.Spec = new(runspec.Spec)
		if err := decodeRunSpec(tx.store, team, id, spec, docs.Spec); err != nil {
			return docs, persistedRunError(err)
		}
	}
	docs.Plan, err = decodeArgumentBody(tx.store, team, id, planArgumentsScope, plan)
	if err != nil {
		return docs, err
	}
	if awardPrefix == "" || !sealedAt.Valid || acceptedGen <= 0 || cancel.Valid || finish.Valid || docs.Spec == nil {
		return docs, nil
	}
	record, err := tx.operator.loadCapabilityRecordTx(ctx, tx, awardPrefix)
	if err != nil {
		return docs, err
	}
	if o := record.StartupOmission; o != nil &&
		o.Team == team &&
		o.RunID == id &&
		o.Identity.RunID == id &&
		o.Identity.RequestHash == requestHash &&
		o.Identity.SpecHash == specHash &&
		o.Identity.PlanHash == docs.PlanHash &&
		o.Identity.Generation == acceptedGen &&
		string(docs.Request.Hash) == requestHash &&
		string(docs.Spec.Hash) == specHash &&
		string(docs.Spec.PlanHash) == docs.PlanHash {
		docs.AcceptedGeneration = o.Identity.Generation
	}
	return docs, nil
}

func runClaimWait(run RunRow) runspec.Setting[time.Duration] {
	if run.Spec != nil {
		return run.Spec.Resolved.Settings.Options.ClaimWait
	}
	return run.Request.Request.Options.ClaimWait
}

// safety: one attempt per generation is not an application retry; the rest are.
const nodeReadColumns = `node_id,status,outcome,status_detail,failure_reason,COALESCE(claimed_by,''),capability_prefix,owner_capability_prefix,generation,attempt,disruptions,ready_at,queue_started_at,group_wait_started_at,lease_expires_at,started_at,finished_at,cancel_requested_at,cancel_reason,state_seq,state_digest,state_actor,expansion,expansion_digest,execution_json,spec_json,spec_hash,output_record,manifest_record,
 (SELECT COUNT(*)-COUNT(DISTINCT generation) FROM node_attempts a
 WHERE a.team=nodes.team AND a.run_id=nodes.run_id AND a.node_id=nodes.node_id)`

func readNodeTx(ctx context.Context, tx *storeTx, team Team, ref runspec.NodeRef) (runstate.NodeRow, error) {
	return scanNodeRef(tx.store, team, ref, tx.QueryRowContext(ctx, readNodeSQL, team, ref.RunID, ref.NodeID))
}

const readNodeSQL = `SELECT ` + nodeReadColumns + ` FROM nodes WHERE team=? AND run_id=? AND node_id=?`

func scanNodeRef(s *Store, team Team, ref runspec.NodeRef, row rowScanner) (runstate.NodeRow, error) {
	node, err := scanNode(s, team, row, ref.RunID)
	if errors.Is(err, sql.ErrNoRows) {
		return runstate.NodeRow{Ref: ref}, notFound("job", string(ref.NodeID))
	}
	return node, err
}

const lifecycleNodeColumns = `node_id,status,outcome,COALESCE(claimed_by,''),capability_prefix,owner_capability_prefix,
 generation,attempt,ready_at,lease_expires_at,finished_at,cancel_requested_at,cancel_reason`

func scanLifecycleNode(row rowScanner, runID runspec.RunID, extra ...any) (runstate.NodeRow, error) {
	v := runstate.NodeRow{Ref: runspec.NodeRef{RunID: runID}}
	var ready, lease, finish, cancel sql.NullInt64
	fields := []any{
		&v.Ref.NodeID, &v.Status, &v.Outcome, &v.ClaimedBy, &v.CapabilityPrefix, &v.OwnerCapabilityPrefix,
		&v.Generation, &v.Attempt, &ready, &lease, &finish, &cancel, &v.CancelReason,
	}
	if err := row.Scan(append(fields, extra...)...); err != nil {
		return v, err
	}
	v.ReadyAt, v.LeaseExpiresAt, v.FinishedAt, v.CancelRequestedAt = stateTime(ready), stateTime(lease), stateTime(finish), stateTime(cancel)
	_, err := nodeState(v)
	return v, err
}

func scanNode(s *Store, team Team, row rowScanner, runID runspec.RunID) (runstate.NodeRow, error) {
	return scanNodeColumns(s, team, row, runID, false)
}

func scanNodeColumns(s *Store, team Team, row rowScanner, runID runspec.RunID, includesRun bool) (runstate.NodeRow, error) {
	v := runstate.NodeRow{Ref: runspec.NodeRef{RunID: runID}}
	var ready, queued, groupWait, lease, start, finish, cancel sql.NullInt64
	var actor, execution, output, manifest []byte
	fields := []any{&v.Ref.NodeID, &v.Status, &v.Outcome, &v.StatusDetail, &v.FailureReason, &v.ClaimedBy, &v.CapabilityPrefix, &v.OwnerCapabilityPrefix, &v.Generation, &v.Attempt, &v.Disruptions, &ready, &queued, &groupWait, &lease, &start, &finish, &cancel, &v.CancelReason, &v.StateSeq, &v.StateDigest, &actor, &v.Expansion, &v.ExpansionDigest, &execution, &v.Spec, &v.SpecHash, &output, &manifest, &v.ApplicationRetries}
	if includesRun {
		fields = append(fields, &v.Ref.RunID)
	}
	err := row.Scan(fields...)
	if err != nil {
		return v, err
	}
	v.Spec, err = decodeNodeSpec(s, team, string(v.Ref.RunID), string(v.Ref.NodeID), v.Spec)
	if err != nil {
		return v, err
	}
	for _, part := range []struct {
		raw []byte
		key **blob.RecordKey
	}{{output, &v.OutputRecord}, {manifest, &v.ManifestRecord}} {
		if len(part.raw) > 0 {
			if err := json.Unmarshal(part.raw, part.key); err != nil {
				return v, authorityError(hosterr.IntegrityFailure, "invalid persisted job record: "+err.Error())
			}
		}
	}
	if len(actor) > 0 {
		if err = json.Unmarshal(actor, &v.StateActor); err != nil {
			return v, authorityError(hosterr.IntegrityFailure, "invalid persisted job actor: "+err.Error())
		}
	}
	if err = json.Unmarshal(execution, &v.Execution); err != nil {
		return v, authorityError(hosterr.IntegrityFailure, "invalid persisted execution: "+err.Error())
	}
	v.GroupWaitStartedAt = stateTime(groupWait)
	v.ReadyAt, v.QueueStartedAt, v.LeaseExpiresAt, v.StartedAt, v.FinishedAt, v.CancelRequestedAt = stateTime(ready), stateTime(queued), stateTime(lease), stateTime(start), stateTime(finish), stateTime(cancel)
	if _, err = nodeState(v); err != nil {
		return v, err
	}
	return v, nil
}

// safety: typed refusals keep their code; anything else reports an undecodable row.
func persistedRunError(err error) error {
	var typed *apierr.Error
	if errors.As(err, &typed) {
		return err
	}
	return authorityError(hosterr.IntegrityFailure, "invalid persisted run: "+err.Error())
}

func stateTime(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := time.Unix(0, v.Int64).UTC()
	return &t
}

const acceptedExpansionsSQL = `SELECT node_id,generation,expansion_body,expansion_digest,expansion_registration FROM nodes WHERE team=? AND run_id=? AND expansion_body IS NOT NULL ORDER BY seq,node_id`

func readAcceptedExpansionsTx(ctx context.Context, tx *storeTx, team Team, id string) (_ []runstate.AcceptedExpansionRow, unavailable bool, _ error) {
	rows, err := tx.queryContext(ctx, acceptedExpansionsSQL, team, id)
	if err != nil {
		return nil, false, err
	}
	var out []runstate.AcceptedExpansionRow
	for rows.Next() {
		var node string
		var generation int64
		var body []byte
		var digest string
		var registrationRaw []byte
		if err = rows.Scan(&node, &generation, &body, &digest, &registrationRaw); err != nil {
			_ = rows.Close()
			return out, false, err
		}
		ref := runspec.NodeRef{RunID: runspec.RunID(id), NodeID: runspec.NodeID(node)}
		if len(body) > 0 {
			if len(registrationRaw) == 0 {
				_ = rows.Close()
				return out, false, errors.New("accepted expansion is missing host masking registrations; start a new run instead of resuming")
			}
			body, err = decodeArgumentBody(tx.store, team, id, expansionBodyArgumentsScope(node), body)
			if err != nil {
				if !tx.listing || !runArgumentsUnreadable(err) {
					return out, false, errors.Join(err, rows.Close())
				}
				unavailable = true
				continue
			}
			bodyHash, err := runspec.CanonicalHash(json.RawMessage(body))
			if err != nil {
				_ = rows.Close()
				return out, false, err
			}
			var registration runspec.SecretRegistration
			if err := decodeRunDocument(tx.store, team, id, expansionArgumentsScope(node), registrationRaw, &registration, registrationArgumentSlots); err != nil {
				if !tx.listing || !runArgumentsUnreadable(err) {
					return out, false, errors.Join(err, rows.Close())
				}
				unavailable = true
				out = append(out, runstate.AcceptedExpansionRow{Source: ref, SourceGeneration: generation, Body: body, BodyHash: string(bodyHash)})
				continue
			}
			if registration.Version != 1 {
				_ = rows.Close()
				return out, false, errors.New("accepted expansion was sealed without host masking registrations; start a new run instead of resuming")
			}
			projected, err := runspec.BuildSecretRegistration(runspec.Request{}, runspec.Resolved{SecretRegistration: registration})
			if err != nil || !reflect.DeepEqual(projected, registration) {
				_ = rows.Close()
				return out, false, errors.New("persisted expansion registration differs from its projection")
			}
			committed, err := runspec.CanonicalHash(struct {
				Body         json.RawMessage
				Registration runspec.SecretRegistration
			}{body, registration})
			if err != nil || string(committed) != digest {
				_ = rows.Close()
				return out, false, errors.New("persisted expansion registration differs from its accepted digest")
			}
			out = append(out, runstate.AcceptedExpansionRow{Source: ref, SourceGeneration: generation, Body: body, BodyHash: string(bodyHash), Registration: registration})
		}
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return out, false, err
	}
	return out, unavailable, nil
}

func readSchedulingSnapshotTx(ctx context.Context, tx *storeTx, team Team, id string) (schedulingSnapshot, error) {
	out := schedulingSnapshot{id: id}
	var cancel, finish sql.NullInt64
	var spec, plan, lineage, fullSpec, compactShared []byte
	var compactRoot runspec.Hash
	err := tx.QueryRowContext(ctx, `SELECT compact_exchange_root,compact_exchange_json,CASE WHEN compact_exchange_root <> '' THEN spec_json END,
 cancel_requested_at,finished_at,COALESCE(claim_spec_json,spec_json),plan_json,lineage_json FROM runs WHERE team=? AND id=?`, team, id).Scan(&compactRoot, &compactShared, &fullSpec, &cancel, &finish, &spec, &plan, &lineage)
	if errors.Is(err, sql.ErrNoRows) {
		return out, notFound("run", id)
	}
	if err != nil {
		return out, err
	}
	out.cancelled, out.finished = cancel.Valid, finish.Valid
	if out.spec, err = decodeClaimSpec(spec); err != nil {
		return out, err
	}
	var execution executionLineage
	if len(lineage) > 0 {
		if err := json.Unmarshal(lineage, &execution); err != nil {
			return out, persistedRunError(err)
		}
	}
	out.retry = execution.Retry
	if out.plan, err = decodeArgumentBody(tx.store, team, id, planArgumentsScope, plan); err != nil {
		return out, err
	}
	if out.expansions, _, err = readAcceptedExpansionsTx(ctx, tx, team, id); err != nil {
		return out, err
	}
	out.nodes, err = readSchedulingNodesTx(ctx, tx, team, id)
	if err == nil && compactRoot != "" {
		err = validateCompactExchangeTx(ctx, tx, team, id, fullSpec, plan, compactShared, compactRoot, out.nodes)
	}
	return out, err
}

func readSchedulingNodesTx(ctx context.Context, tx *storeTx, team Team, id string) ([]runstate.NodeRow, error) {
	rows, err := tx.queryContext(ctx, `SELECT `+lifecycleNodeColumns+`,expansion,spec_json FROM nodes WHERE team=? AND run_id=? ORDER BY seq,node_id`, team, id)
	if err != nil {
		return nil, err
	}
	var nodes []runstate.NodeRow
	for rows.Next() {
		var expansion runstate.ExpansionState
		var spec []byte
		node, err := scanLifecycleNode(rows, runspec.RunID(id), &expansion, &spec)
		if err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		node.Expansion = expansion
		node.Spec, err = decodeNodeSpec(tx.store, team, id, string(node.Ref.NodeID), spec)
		if err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		nodes = append(nodes, node)
	}
	return nodes, errors.Join(rows.Err(), rows.Close())
}

func readSnapshotTx(ctx context.Context, tx *storeTx, team Team, id string) (RunSnapshot, error) {
	out := RunSnapshot{StoreNow: tx.now(ctx)}
	var err error
	if out.Run, err = readRunTx(ctx, tx, team, id); err != nil {
		return out, err
	}
	out.Expansions = out.Run.expansions
	out.Nodes, err = readSnapshotNodesTx(ctx, tx, team, id, 0, false)
	return out, err
}

func readSnapshotNodesTx(ctx context.Context, tx *storeTx, team Team, id string, after int64, delta bool) (_ []runstate.NodeRow, err error) {
	query := `SELECT ` + nodeReadColumns + ` FROM nodes WHERE team=? AND run_id=? ORDER BY seq,node_id`
	args := []any{team, id}
	if delta {
		query = `WITH changed AS (
 SELECT node_id FROM node_revisions WHERE team=? AND run_id=? AND revision>?
) SELECT ` + nodeReadColumns + ` FROM nodes WHERE team=? AND run_id=? AND node_id IN (SELECT node_id FROM changed) ORDER BY seq,node_id`
		args = []any{team, id, after, team, id}
	}
	rows, err := tx.queryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer closeRowsInto(rows, &err)
	var nodes []runstate.NodeRow
	for rows.Next() {
		node, err := scanNode(tx.store, team, rows, runspec.RunID(id))
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, node)
	}
	return nodes, rows.Err()
}
