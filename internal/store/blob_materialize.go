package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"

	protolimits "github.com/sparkwing-dev/sparkwing/sparkwing/protocol/limits"
)

func (r *blobRecords) CopyMaterializedRecords(ctx context.Context, tx *storeTx, team Team, actor runstate.Actor, ref runspec.NodeRef, source runstate.MaterializeSource) (materializedRecords, error) {
	result := materializedRecords{}
	a, err := materializationActorTx(ctx, tx, team, actor, ref)
	if err != nil {
		return result, err
	}
	if a.source.Kind != blob.UploadOwnerUnit || runspec.RunID(a.source.RunID) != ref.RunID || !slices.Contains(a.capability.Grants, capability.DataRead) {
		return result, blob.ErrDigestNotReadable
	}
	target, err := readNodeTx(ctx, tx, team, ref)
	if err != nil {
		return result, err
	}
	records := *r
	records.tenant = &Tenant{s: tx.store, team: team}
	keys, err := materializationKeysTx(ctx, tx, team, a, target, source)
	if err != nil {
		return result, err
	}
	var batch []blobRecordMutation
	var expiries []time.Time
	for _, key := range keys {
		scope, err := blob.RecordNamespace(key)
		if err != nil {
			return result, err
		}
		record, found, err := readBlobRecordTx(ctx, tx, key, scope)
		if err != nil {
			return result, err
		}
		if !found || record.ExpiresAt.Set && !record.Pinned && !record.ExpiresAt.Value.After(tx.now(ctx)) {
			return result, blob.ErrNotFound
		}
		if record.ExpiresAt.Set && !record.Pinned {
			expiries = append(expiries, record.ExpiresAt.Value)
		}
		if record.Key.Scope.Repo != a.authority.Repo || record.Key.Scope.Pipeline != a.pipeline || runspec.NodeID(record.Key.Scope.Job) != ref.NodeID {
			return result, blob.ErrDigestNotReadable
		}
		if !scopeAcceptsCopy(a.authority.Ref.Scope, record.Key.Scope.Ref) {
			return result, blob.ErrNotFound
		}
		members, err := records.readMembers(ctx, tx, record)
		if err != nil {
			return result, err
		}
		parts := []struct {
			kind   blob.Kind
			digest blob.Digest
		}{{key.Kind, record.Digest}}
		if record.ManifestDigest.Set {
			parts = append(parts, struct {
				kind   blob.Kind
				digest blob.Digest
			}{blob.KindManifest, record.ManifestDigest.Value})
		}
		for _, part := range parts {
			if part.kind != blob.KindOutput && part.kind != blob.KindManifest {
				return result, blob.ErrIntegrity
			}
			if part.kind == blob.KindOutput {
				size, err := requireBlobTx(ctx, tx, team, part.digest)
				if err != nil {
					return result, err
				}
				if size > protolimits.NodeOutputBytes {
					return result, blob.ErrIntegrity
				}
			}
			copy := record
			copy.Key, copy.RefFacts = materializedKey(team, a, target, part.kind), a.authority.Ref
			copy.Digest, copy.ManifestDigest = part.digest, runspec.Optional[blob.Digest]{}
			copy.ExpiresAt, copy.Pinned = runspec.Optional[time.Time]{}, false
			namespace, err := blob.RecordNamespace(copy.Key)
			if err != nil {
				return result, err
			}
			mutation := blobRecordMutation{record: copy, scope: namespace}
			if part.kind == blob.KindManifest {
				mutation.members = members
				result.Manifest = &copy.Key
			} else {
				result.Output = &copy.Key
			}
			batch = append(batch, mutation)
		}
	}
	if err := records.verifyMaterializedBlobs(ctx, tx, batch); err != nil {
		return materializedRecords{}, err
	}

	if err := checkOwnerTx(ctx, tx, team, actor, string(ref.RunID)); err != nil {
		return materializedRecords{}, err
	}
	for _, expiry := range expiries {
		if !expiry.After(tx.now(ctx)) {
			return materializedRecords{}, blob.ErrNotFound
		}
	}
	if _, err := records.mutateRecordsTx(ctx, tx, a, batch, true, &target); err != nil {
		return materializedRecords{}, err
	}
	return result, nil
}

func (r *blobRecords) verifyMaterializedBlobs(ctx context.Context, tx *storeTx, batch []blobRecordMutation) (pending error) {
	if len(batch) == 0 {
		return nil
	}
	verifier, ok := r.manifests.(interface {
		VerifyBlob(context.Context, blob.Blob) error
	})
	if !ok {
		return authorityError(hosterr.Unavailable, "verified result byte reader is not configured")
	}
	digests := map[blob.Digest]bool{}
	for _, change := range batch {
		digests[change.record.Digest] = true
		for _, member := range change.members {
			digests[member.Digest] = true
		}
	}
	for digest := range digests {
		size, err := requireBlobTx(ctx, tx, r.tenant.team, digest)
		if err != nil {
			return err
		}
		expected := blob.Blob{Team: string(r.tenant.team), Digest: digest, Size: size}
		_, err = tx.blobIO.read(fmt.Sprintf("blob:%s:%d", digest, size), func(ctx context.Context) ([]blob.Member, error) {
			return nil, verifier.VerifyBlob(ctx, expected)
		})
		if errors.Is(err, errBlobIOPending) {
			pending = err
		} else if err != nil {
			return err
		}
	}
	return pending
}

func materializedKey(team Team, a blobActor, row runstate.NodeRow, kind blob.Kind) blob.RecordKey {
	return blob.MaterializedRecordKey(string(team), string(row.Ref.RunID), string(row.Ref.NodeID), row.StateSeq+1, a.authority.Repo, a.authority.Ref.Scope, a.pipeline, kind)
}

func materializationKeysTx(ctx context.Context, tx *storeTx, team Team, a blobActor, target runstate.NodeRow, source runstate.MaterializeSource) ([]blob.RecordKey, error) {
	if source.Kind == runstate.SourceCoalesced {
		return nil, authorityError(hosterr.Unavailable, "coalesced source read-edge authority is not configured")
	}
	ref, err := materializationRef(team, source)
	if err != nil {
		return nil, err
	}
	var repo, pipeline string
	var request []byte
	if err := tx.QueryRowContext(ctx, "SELECT repo_key,pipeline,request_json FROM runs WHERE team=? AND id=?", team, ref.RunID).Scan(&repo, &pipeline, &request); err != nil {
		return nil, err
	}
	var sealed runspec.SealedRequest
	if err := json.Unmarshal(request, &sealed); err != nil {
		return nil, err
	}
	if repo != string(a.authority.Repo) || pipeline != a.pipeline || ref.NodeID != target.Ref.NodeID || !scopeAcceptsCopy(a.authority.Ref.Scope, blob.ScopeFor(sealed.Provenance)) {
		return nil, blob.ErrDigestNotReadable
	}
	row, err := readNodeTx(ctx, tx, team, ref)
	if err != nil {
		return nil, err
	}
	var keys []blob.RecordKey
	for _, key := range []*blob.RecordKey{row.OutputRecord, row.ManifestRecord} {
		if key != nil {
			if key.Team != string(team) {
				return nil, blob.ErrDigestNotReadable
			}
			// safety: a result another host wrote is a miss here, so the job runs again.
			if !scopeAcceptsCopy(a.authority.Ref.Scope, key.Scope.Ref) {
				// safety: no job ID, because an accepted ID can contain a secret value and this log has no run masker.
				slog.Warn("retry cannot reuse source outputs; record scope is not readable in the retry scope", "team", team, "run", target.Ref.RunID, "source_run", ref.RunID, "record_kind", key.Kind)
				return nil, blob.ErrNotFound
			}
			keys = append(keys, *key)
		}
	}
	return keys, nil
}

var _ materializationRecords = (*blobRecords)(nil)

func tryMaterializationTx(ctx context.Context, tx *storeTx, team Team, request ReconcileRequest) (bool, error) {
	attempt, err := savepointTx(ctx, tx, "materialize_result")
	if err != nil {
		return false, err
	}

	_, err = transitionNodeStateTx(ctx, tx, team, nodeTransition{Ref: request.Ref, Actor: request.Actor, Cause: causeMaterialize, Extra: transitionExtra{Materialize: request.Source}})
	if err != nil {
		if !blob.IsCacheMiss(err) {
			return false, err
		}
		if rollback := attempt.rollback(ctx, tx); rollback != nil {
			return false, errors.Join(err, rollback)
		}
	}
	return err == nil, attempt.release(ctx, tx)
}

// safety: The controller copies only the retry's sealed scope; it has no runner credential.
func materializationActorTx(ctx context.Context, tx *storeTx, team Team, actor runstate.Actor, ref runspec.NodeRef) (blobActor, error) {
	if actor.Kind != runstate.ActorController {
		return resolveBlobAuthorityTx(ctx, tx, team, blob.Authority{CapabilityRef: actor.CapabilityPrefix}, capability.DataWrite)
	}
	if err := checkOwnerTx(ctx, tx, team, actor, string(ref.RunID)); err != nil {
		return blobActor{}, err
	}
	id := string(ref.RunID)
	var stopped bool
	var requestBody, lineageBody []byte
	err := tx.QueryRowContext(ctx, `SELECT finished_at IS NOT NULL OR cancel_requested_at IS NOT NULL,request_json,lineage_json FROM runs WHERE team=? AND id=?`, team, ref.RunID).Scan(&stopped, &requestBody, &lineageBody)
	if errors.Is(err, sql.ErrNoRows) {
		return blobActor{}, notFound("run", id)
	}
	if err != nil {
		return blobActor{}, err
	}
	var lineage executionLineage
	if len(lineageBody) > 0 {
		if err := json.Unmarshal(lineageBody, &lineage); err != nil {
			return blobActor{}, persistedRunError(err)
		}
	}
	if stopped || lineage.Retry == nil || lineage.Retry.Mode != "failed" {
		return blobActor{}, holderRefusal()
	}
	var request runspec.SealedRequest
	if err := decodeRunRequest(tx.store, team, id, requestBody, &request); err != nil {
		return blobActor{}, persistedRunError(err)
	}
	facts, err := runRefFacts(request, "")
	if err != nil {
		return blobActor{}, err
	}
	return blobActor{
		owner:      &actor,
		authority:  blob.Authority{Repo: request.Request.Git.Repository.Key, Ref: facts},
		source:     blob.UploadIdentity{Kind: blob.UploadOwnerUnit, Team: string(team), RunID: id},
		capability: capability.Capability{Team: string(team), Grants: []capability.Grant{capability.DataRead, capability.DataWrite}, Data: &capability.DataScope{WriteRef: facts.Scope.CapabilityScope()}},
		pipeline:   request.Request.Pipeline,
	}, nil
}
