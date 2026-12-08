package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

const jobBlobInput = `WITH input(team,repo,digest,run_id,job,pipeline,now,refs,memo,verified_default,parent_run) AS (
    VALUES(?,?,?,?,?,?,?,?,?,?,?)
), read_refs AS MATERIALIZED (
    SELECT value FROM input i,json_each(i.refs)
), pinned_jobs(pipeline,job,run_id) AS MATERIALIZED (
    SELECT p.pipeline,r.value->>'job',p.run_id FROM json_each(?) r
    CROSS JOIN pipeline_success_pins p WHERE p.team=? AND p.pipeline=r.value->>'pipeline'
), retained_runs(run_id) AS MATERIALIZED (
    SELECT p.run_id FROM pipeline_success_pins p WHERE p.team=?
) `

const (
	jobBlobRows    = `SELECT ` + blobReadCandidateColumns + ` FROM input i CROSS JOIN `
	jobMemberRows  = jobBlobRows + `blob_members m INDEXED BY idx_blob_members_member CROSS JOIN `
	jobMemberScope = `m.team=i.team AND m.member_digest=i.digest AND `
)

// safety: The filter must retain every record the canonical edge check could authorize.
const jobBlobScope = ` AND b.team=i.team AND b.repo_key=i.repo
AND CASE
    WHEN b.kind IN ('output','manifest') THEN b.run_id=i.run_id OR (b.pipeline,b.node_id,b.run_id) IN (
        SELECT pipeline,job,run_id FROM pinned_jobs
    )
    WHEN b.kind IN ('memo','depcache') THEN b.ref_scope IN (SELECT value FROM read_refs)
        AND (NOT i.verified_default OR b.verified_default_branch=1)
        AND (b.kind='depcache' OR (i.memo AND b.run_id IS NULL AND b.pipeline=i.pipeline AND b.source_node_id=i.job))
    WHEN b.kind='prepared' THEN b.run_id IN (i.run_id,i.parent_run)
    WHEN b.kind IN ('binary','source_bundle') THEN b.source_run_id=i.run_id OR b.run_id=i.run_id
    ELSE TRUE END
AND (b.expires_at IS NULL OR b.expires_at>i.now OR
    (b.run_id IS NOT NULL AND b.run_id IN (SELECT run_id FROM retained_runs)))`

// perf: Existence checks can stop on the first authorized match, even when several records or manifests name the same bytes.
const jobBlobCandidatesSQL = jobBlobInput +
	jobBlobRows + `blob_records b INDEXED BY idx_blob_records_digest WHERE b.digest=i.digest` + jobBlobScope + ` UNION ALL ` +
	jobBlobRows + `blob_records b INDEXED BY idx_blob_records_manifest WHERE b.manifest_digest=i.digest` + jobBlobScope + ` UNION ALL ` +
	jobMemberRows + `blob_records b INDEXED BY idx_blob_records_manifest WHERE ` + jobMemberScope + `b.manifest_digest=m.manifest_digest` + jobBlobScope + ` UNION ALL ` +
	jobMemberRows + `blob_records b INDEXED BY idx_blob_records_digest WHERE ` + jobMemberScope + `b.digest=m.manifest_digest AND b.kind='manifest'` + jobBlobScope

func firstJobBlobEdgeTx(ctx context.Context, tx *storeTx, a blobActor, digest blob.Digest, spec nodewire.JobSpec) (blob.ReadSet, error) {
	set := blob.ReadSet{Reader: a.authority.Attempt.Value}
	refs, err := json.Marshal(a.capability.Data.ReadRefs)
	if err != nil {
		return set, err
	}
	references, err := json.Marshal(spec.References)
	if err != nil {
		return set, err
	}
	var memoErr error
	if spec.Memo == nil {
		memoErr = blob.ErrDigestNotReadable
	}
	reads := blobCandidateReads{memo: func() error { return memoErr }}
	rows, err := tx.queryContext(ctx, jobBlobCandidatesSQL, a.capability.Team, a.authority.Repo, digest,
		set.Reader.RunID, set.Reader.NodeID, a.pipeline, tx.now(ctx).UnixNano(), string(refs), spec.Memo != nil,
		a.authority.Ref.DefaultBranchVerified, a.request.Lineage.ParentRunID, string(references), a.capability.Team, a.capability.Team)
	if err != nil {
		return set, err
	}
	var candidates []blobReadCandidate
	for rows.Next() {
		c, err := scanBlobReadCandidate(rows)
		if err != nil {
			return set, errors.Join(err, rows.Close())
		}
		if c.kind != blob.KindMemo && c.kind != blob.KindDepcache {
			candidates = append(candidates, c)
			continue
		}
		edge, allowed, err := blobCandidateEdgeWithReadsTx(ctx, tx, a, c, reads)
		if err != nil {
			return set, errors.Join(err, rows.Close())
		}
		if allowed {
			set.Edges = append(set.Edges, c.readEdge(a, digest, edge))
			return set, rows.Close()
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return set, err
	}
	return blobReadCandidateEdgesTx(ctx, tx, a, digest, candidates, anyBlobReadEdge)
}
