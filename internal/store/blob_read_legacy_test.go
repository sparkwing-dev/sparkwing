package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	protolimits "github.com/sparkwing-dev/sparkwing/sparkwing/protocol/limits"
)

// safety: keep the pre-batch evaluator independent so parity checks catch shared policy mistakes.
func legacyBlobReadSetTx(ctx context.Context, tx *storeTx, a blobActor, digest blob.Digest) (blob.ReadSet, error) {
	set := blob.ReadSet{Reader: a.authority.Attempt.Value}
	rows, err := tx.queryContext(ctx, `SELECT `+blobReadCandidateColumns+` FROM blob_records b WHERE b.team=? AND b.repo_key=? AND (b.expires_at IS NULL OR b.expires_at>? OR EXISTS(SELECT 1 FROM pipeline_success_pins p WHERE p.team=b.team AND p.run_id=b.run_id)) AND (b.digest=? OR b.manifest_digest=? OR EXISTS(SELECT 1 FROM blob_members m WHERE m.team=b.team AND m.member_digest=? AND (m.manifest_digest=b.manifest_digest OR (b.kind='manifest' AND m.manifest_digest=b.digest))))`, a.capability.Team, a.authority.Repo, tx.now(ctx).UnixNano(), digest, digest, digest)
	if err != nil {
		return set, err
	}
	var candidates []blobReadCandidate
	for rows.Next() {
		c, err := scanBlobReadCandidate(rows)
		if err != nil {
			return set, errors.Join(err, rows.Close())
		}
		candidates = append(candidates, c)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return set, err
	}
	for _, c := range candidates {
		edge, allowed, err := legacyBlobCandidateEdgeTx(ctx, tx, a, c)
		if err != nil {
			return set, err
		}
		if !allowed {
			continue
		}
		edge.Reader = set.Reader
		edge.Source = c.source.Attempt.Value
		edge.Digest = digest
		edge.Record = blob.RecordKey{Team: a.capability.Team, Kind: c.kind, Name: c.name, Scope: blob.Scope{Repo: runspec.RepoKey(c.repo), Ref: c.facts.Scope, Pipeline: c.pipeline, Job: c.source.Attempt.Value.NodeID}}
		set.Edges = append(set.Edges, edge)
	}
	return set, nil
}

func legacyBlobCandidateEdgeTx(ctx context.Context, tx *storeTx, a blobActor, c blobReadCandidate) (blob.ReadEdge, bool, error) {
	edge := blob.ReadEdge{}
	if c.kind == blob.KindMemo && c.run != "" {
		return edge, false, nil
	}
	if ((c.kind != blob.KindPrepared && c.kind != blob.KindOutput && c.kind != blob.KindManifest) && c.ref != c.facts.Scope.CapabilityScope()) || (c.facts.Scope.Verified && (c.facts.AppDeliveryKey == "" || c.facts.SHA == "")) || (c.facts.DefaultBranchVerified && (!c.facts.Scope.Verified || c.facts.Scope.Ref != c.facts.DefaultBranch)) {
		return edge, false, nil
	}
	scope := a.capability.Data
	if c.kind == blob.KindPrepared {
		edge.Kind = blob.EdgePrepared
		pipeline := a.pipeline
		if c.run != a.source.RunID {
			if c.run != a.request.Lineage.ParentRunID {
				return edge, false, nil
			}
			parent, eligible, err := preparedParentTx(ctx, tx, a)
			if err != nil || !eligible {
				return edge, false, err
			}
			pipeline = parent.Pipeline
		}
		owner := a.source.Kind == blob.UploadOwnerUnit && a.source.Unit.Set && (a.source.Unit.Value.Kind == blob.UploadPlanUnit || a.source.Unit.Value.Kind == blob.UploadTriggerUnit)
		node := a.capability.Unit == capability.UnitNode && a.capability.Binding.Kind == capability.BindingNode && scope.Use == capability.DataClaim && a.capability.Audience == capability.Controller
		eval := a.capability.Unit == capability.UnitEval && a.capability.Binding.Kind == capability.BindingNode && a.capability.Binding.Expansion != nil && scope.Use == capability.DataExpansion && a.capability.Audience == capability.Controller
		return edge, a.capability.Issuance != capability.Delegate && scope.Use != capability.DataRemoteCache && a.capability.Delivery != capability.DeliveryBootstrap && (owner || node || eval) && c.source.RunID == c.run && c.name == "pipeline" && c.pipeline == pipeline && c.facts == a.preparedFacts, nil
	}
	if scope.Use == capability.DataRemoteCache {
		allowed := c.facts.DefaultBranchVerified && slices.Contains(scope.ReadRefs, c.ref) && c.kind != blob.KindBinary && c.kind != blob.KindSourceBundle
		edge.Kind = blob.EdgeMemoScope
		return edge, allowed, nil
	}
	if c.kind == blob.KindSourceBundle && c.source.Kind == blob.UploadSubmission {
		if c.run != a.source.RunID {
			return edge, false, nil
		}
		var raw []byte
		if err := tx.QueryRowContext(ctx, "SELECT request_json FROM runs WHERE team=? AND id=?", a.capability.Team, c.run).Scan(&raw); err != nil {
			return edge, false, err
		}
		var seal runspec.SealedRequest
		if err := json.Unmarshal(raw, &seal); err != nil {
			return edge, false, err
		}
		edge.Kind = blob.EdgeSealedSource
		return edge, seal.Request.Source.BundleDigest.Set && seal.Request.Source.BundleDigest.Value == string(c.digest), nil
	}
	if a.capability.Delivery == capability.DeliveryBootstrap || a.capability.Unit == capability.UnitNode && !a.authority.Attempt.Set {
		return edge, false, nil
	}
	if c.kind == blob.KindBinary || c.kind == blob.KindSourceBundle {
		edge.Kind = blob.EdgeOwnUpload
		return edge, c.source == a.source, nil
	}
	if c.kind == blob.KindMemo || c.kind == blob.KindDepcache {
		allowed := slices.Contains(scope.ReadRefs, c.ref) && (!a.authority.Ref.DefaultBranchVerified || c.facts.DefaultBranchVerified)
		if c.ref != a.authority.Ref.Scope.CapabilityScope() {
			verifiedDefault := c.facts.DefaultBranchVerified && c.facts.Scope.Ref == a.authority.Ref.DefaultBranch
			verifiedBase := c.kind == blob.KindDepcache && a.authority.Ref.PullRequestBase.Set && c.facts.Scope.Ref == a.authority.Ref.PullRequestBase.Value
			writer, ok := blob.WriterDefault(a.authority.Ref.Scope, scope.ReadRefs)
			writerDefault := ok && c.facts.Scope == writer
			allowed = allowed && (c.facts.Scope.Verified && (verifiedDefault || verifiedBase) || writerDefault)
		}
		if c.kind == blob.KindMemo {
			allowed = allowed && c.pipeline == a.pipeline && a.authority.Attempt.Set && c.source.Attempt.Value.NodeID == a.authority.Attempt.Value.NodeID
			if allowed {
				if err := requireBlobMemoTx(ctx, tx, a); errors.Is(err, blob.ErrDigestNotReadable) {
					return edge, false, nil
				} else if err != nil {
					return edge, false, err
				}
			}
		}
		edge.Kind = blob.EdgeMemoScope
		return edge, allowed, nil
	}
	if a.source.Kind == blob.UploadOwnerUnit && (a.capability.Unit == capability.UnitTrigger || a.capability.Unit == capability.UnitPlan) {
		if c.run != a.source.RunID {
			return edge, false, nil
		}
		selected, err := legacyBlobCandidateSelectedTx(ctx, tx, a.capability.Team, c)
		edge.Kind = blob.EdgeDependency
		return edge, selected, err
	}
	if source := a.source.Unit.Value.Source; a.source.Kind == blob.UploadOwnerUnit && a.capability.Unit == capability.UnitEval && source.Set {
		edge.Kind = blob.EdgeDependency
		if c.kind == blob.KindOutput && c.run == source.Value.RunID && c.node == source.Value.NodeID && c.attempt == source.Value.Attempt && c.generation == source.Value.Generation {
			return edge, true, nil
		}
		approval, err := approvalEvaluationReaderTx(ctx, tx, a.capability)
		if err != nil {
			return edge, false, err
		}
		if !approval || c.kind != blob.KindOutput || c.run != source.Value.RunID {
			return edge, false, nil
		}
		selected, err := legacyBlobCandidateSelectedTx(ctx, tx, a.capability.Team, c)
		if err != nil || !selected {
			return edge, false, err
		}
		err = bindingDeclaredReadTx(ctx, tx, a.capability, capability.Target{Team: a.capability.Team, RunID: c.run, NodeID: c.node, SourceGeneration: c.generation})
		if refusal(err) {
			return edge, false, nil
		}
		return edge, err == nil, err
	}
	if !a.authority.Attempt.Set {
		return edge, false, nil
	}
	reader := a.authority.Attempt.Value
	if c.run == reader.RunID && c.node == reader.NodeID && c.attempt == reader.Attempt && c.generation == reader.Generation {
		edge.Kind = blob.EdgeMemoHit
		return edge, true, nil
	}
	if c.run == "" || c.node == "" {
		return edge, false, nil
	}
	selected, err := legacyBlobCandidateSelectedTx(ctx, tx, a.capability.Team, c)
	if err != nil || !selected {
		return edge, false, err
	}
	if c.run == reader.RunID {
		deps, _, err := blobDependenciesTx(ctx, tx, Team(a.capability.Team), reader.RunID, reader.NodeID)
		edge.Kind = blob.EdgeDependency
		return edge, deps[c.node], err
	}
	_, refs, err := blobDependenciesTx(ctx, tx, Team(a.capability.Team), reader.RunID, reader.NodeID)
	if err != nil {
		return edge, false, err
	}
	if !slices.Contains(scope.ReadRefs, c.ref) {
		return edge, false, nil
	}
	for _, ref := range refs {
		if ref.Pipeline != c.pipeline || ref.Job != c.node {
			continue
		}
		pinned, err := legacyLatestSuccessPinTx(ctx, tx, Team(a.capability.Team), c.pipeline, c.run)
		edge.Kind = blob.EdgeDeclaredReference
		return edge, pinned, err
	}
	return edge, false, nil
}

func legacyBlobCandidateSelectedTx(ctx context.Context, tx *storeTx, team string, c blobReadCandidate) (bool, error) {
	row, err := readNodeTx(ctx, tx, Team(team), runspec.NodeRef{RunID: runspec.RunID(c.run), NodeID: runspec.NodeID(c.node)})
	if err != nil {
		return false, err
	}
	if row.Status != runstate.StatusDone {
		return false, nil
	}
	for _, key := range []*blob.RecordKey{row.OutputRecord, row.ManifestRecord} {
		if key == nil || key.Team != team || key.Kind != c.kind || key.Name != c.name {
			continue
		}
		namespace, err := blob.RecordNamespace(*key)
		if err != nil {
			return false, err
		}
		if namespace == c.scope {
			return true, nil
		}
	}
	return false, nil
}

func legacyReadableBlobsTx(ctx context.Context, tx *storeTx, team Team, request blob.HasManyRequest) (blob.Presence, error) {
	result := blob.Presence{}
	p, err := resolveTeamAuthorityTx(ctx, tx, team, capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: request.Authority.CapabilityRef}, sameTeam)
	if err != nil {
		return result, err
	}
	grant := capability.DataRead
	if p.Capability.Delivery == capability.DeliveryBootstrap {
		grant = capability.SourceRead
	}
	a, err := resolveBlobAuthorityTx(ctx, tx, team, request.Authority, grant)
	if err != nil {
		return result, err
	}
	seen := map[blob.Digest]bool{}
	for _, digest := range request.Digests {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if err := tx.checkBlobBudget(ctx, request.Budget); err != nil {
			return blob.Presence{}, err
		}
		if seen[digest] {
			continue
		}
		seen[digest] = true
		if _, err := requireBlobTx(ctx, tx, team, digest); errors.Is(err, blob.ErrNotFound) {
			continue
		} else if err != nil {
			return result, err
		}
		own, err := readOwnBlobReceiptTx(ctx, tx, a.source, digest)
		if err != nil {
			return result, err
		}
		set, err := legacyBlobReadSetTx(ctx, tx, a, digest)
		if err != nil {
			return result, err
		}
		if own.Set || len(set.Edges) > 0 {
			result.Present = append(result.Present, digest)
		}
	}
	if err := tx.checkBlobBudget(ctx, request.Budget); err != nil {
		return blob.Presence{}, err
	}
	return result, nil
}

func legacyBlobRecordReadableTx(ctx context.Context, tx *storeTx, a blobActor, key blob.RecordKey, namespace string) error {
	c, err := scanBlobReadCandidate(tx.QueryRowContext(ctx, "SELECT "+blobReadCandidateColumns+" FROM blob_records b WHERE b.team=? AND b.kind=? AND b.scope=? AND b.name=?", key.Team, key.Kind, namespace, key.Name))
	if errors.Is(err, sql.ErrNoRows) {
		return blob.ErrNotFound
	}
	if err != nil {
		return err
	}
	if c.repo != string(key.Scope.Repo) || c.ref != key.Scope.Ref.CapabilityScope() || c.pipeline != key.Scope.Pipeline {
		return blob.ErrDigestNotReadable
	}
	if key.Kind == blob.KindPrepared && (key.Scope.Key != c.run || key.Scope.Job != "" || key.Name != "pipeline") {
		return blob.ErrDigestNotReadable
	}
	if key.Kind == blob.KindMemo && (!c.source.Attempt.Set || c.source.Attempt.Value.NodeID != key.Scope.Job) {
		return blob.ErrDigestNotReadable
	}
	_, allowed, err := legacyBlobCandidateEdgeTx(ctx, tx, a, c)
	if err != nil {
		return err
	}
	if !allowed {
		return blob.ErrDigestNotReadable
	}
	return nil
}

func (r *blobRecords) legacyAuthorizeDigestTx(ctx context.Context, tx *storeTx, a blobActor, kind blob.Kind, digest blob.Digest) error {
	own, err := readOwnBlobReceiptTx(ctx, tx, a.source, digest)
	if err != nil {
		return err
	}
	request := blob.EdgeRequest{TargetKind: kind, Authority: a.authority, Digest: digest, OwnReceipt: own}
	// perf: the read set holds every record sharing the digest, and every job's empty output shares one.
	if !blob.OwnReceiptAuthorizes(request) {
		if request.ReadSet, err = legacyBlobReadSetTx(ctx, tx, a, digest); err != nil {
			return err
		}
		if err := blob.AuthorizeEdge(request); err != nil {
			return err
		}
	}
	_, err = requireBlobTx(ctx, tx, r.tenant.team, digest)
	return err
}

func legacyBlobUploadReservationSizeTx(ctx context.Context, tx *storeTx, team Team, a blobActor, intent blob.UploadIntent) (bytes, objects int64, err error) {
	own, err := readOwnBlobReceiptTx(ctx, tx, a.source, intent.Digest)
	if err != nil {
		return 0, 0, err
	}
	set, err := legacyBlobReadSetTx(ctx, tx, a, intent.Digest)
	if err != nil {
		return 0, 0, err
	}
	if !own.Set && len(set.Edges) == 0 {
		return intent.Size, 1, nil
	}
	size, err := requireBlobTx(ctx, tx, team, intent.Digest)
	if errors.Is(err, blob.ErrNotFound) {
		return intent.Size, 1, nil
	}
	if err != nil {
		return 0, 0, err
	}
	if size != intent.Size {
		return 0, 0, blob.ErrIntegrity
	}
	return 0, 0, nil
}

func (r *blobRecords) legacyLookupRecordTx(ctx context.Context, tx *storeTx, a blobActor, request blob.RecordLookup) (blob.RecordLookupResult, error) {
	result := blob.RecordLookupResult{}
	key := request.Key
	if key.Team != string(r.tenant.team) || key.Scope.Repo != a.authority.Repo {
		return result, blob.ErrDigestNotReadable
	}
	namespace, err := blob.RecordNamespace(key)
	if err != nil {
		return result, err
	}
	record, found, err := readBlobRecordTx(ctx, tx, key, namespace)
	if err != nil {
		return result, err
	}
	if !found && key.Kind == blob.KindPrepared && key == blob.PreparedRecordKey(key.Team, a.source.RunID, a.authority.Repo, a.pipeline) {
		parent, eligible, err := preparedParentTx(ctx, tx, a)
		if err != nil || !eligible {
			return result, err
		}
		request.Key = blob.PreparedRecordKey(key.Team, a.request.Lineage.ParentRunID, a.authority.Repo, parent.Pipeline)
		inherited, err := r.legacyLookupRecordTx(ctx, tx, a, request)
		if inherited.Found {
			inherited.Record.Key = key
			inherited.PreparedParent = true
		}
		return inherited, err
	}
	if !found || (record.ExpiresAt.Set && !record.Pinned && !record.ExpiresAt.Value.After(tx.now(ctx))) {
		return result, nil
	}
	// safety: a verified default-branch reader shares its ref with merged pull requests and with pushes made
	// before a rename, so it takes cache records only when they carry the same default-branch evidence.
	if request.VerifiedDefaultOnly || a.authority.Ref.DefaultBranchVerified && (key.Kind == blob.KindMemo || key.Kind == blob.KindDepcache) {
		facts := record.RefFacts
		if !record.VerifiedDefault() || (a.authority.Ref.DefaultBranch != "" && facts.Scope.Ref != a.authority.Ref.DefaultBranch) {
			return result, nil
		}
	}
	if err := legacyBlobRecordReadableTx(ctx, tx, a, key, namespace); err != nil {
		return result, err
	}
	if err := r.legacyAuthorizeDigestTx(ctx, tx, a, key.Kind, record.Digest); err != nil {
		return result, err
	}
	if key.Kind == blob.KindOutput || (key.Kind == blob.KindMemo && key.Name == "output") {
		size, err := requireBlobTx(ctx, tx, r.tenant.team, record.Digest)
		if err != nil {
			return result, err
		}
		if size > protolimits.NodeOutputBytes {
			return result, blob.ErrIntegrity
		}
	}
	if record.ManifestDigest.Set {
		if err := r.legacyAuthorizeDigestTx(ctx, tx, a, key.Kind, record.ManifestDigest.Value); err != nil {
			return result, err
		}
	}
	members, err := r.readMembers(ctx, tx, record)
	if err != nil {
		return result, err
	}
	digests := []blob.Digest{record.Digest}
	if record.ManifestDigest.Set {
		digests = append(digests, record.ManifestDigest.Value)
	}
	for _, m := range members {
		digests = append(digests, m.Digest)
	}
	result.ReadSet.Reader = a.authority.Attempt.Value
	for _, digest := range digests {
		if _, err := requireBlobTx(ctx, tx, r.tenant.team, digest); err != nil {
			return result, err
		}
		own, err := readOwnBlobReceiptTx(ctx, tx, a.source, digest)
		if err != nil {
			return result, err
		}
		set, err := legacyBlobReadSetTx(ctx, tx, a, digest)
		if err != nil {
			return result, err
		}
		if err := blob.AuthorizeEdge(blob.EdgeRequest{TargetKind: key.Kind, Authority: a.authority, Digest: digest, ReadSet: set, OwnReceipt: own}); err != nil {
			return result, err
		}
		for i := range set.Edges {
			set.Edges[i].Record = key
		}
		if own.Set {
			set.Edges = append(set.Edges, blob.ReadEdge{Kind: blob.EdgeOwnUpload, Reader: set.Reader, Source: own.Value.Identity.Attempt.Value, Record: key, Digest: digest})
		}
		result.ReadSet.Edges = append(result.ReadSet.Edges, set.Edges...)
	}
	result.Found, result.Record, result.Members = true, record, members
	result.VerifiedDefault = request.VerifiedDefaultOnly
	return result, nil
}

func legacyLatestSuccessPinTx(ctx context.Context, tx *storeTx, team Team, pipeline, run string) (bool, error) {
	query := latestRunQuery(`SELECT team,run_id AS id,finished_at,1 AS current_pin FROM pipeline_success_pins WHERE team=? AND pipeline=?`, latestReferencePin)
	var selectedTeam Team
	var selected string
	err := tx.QueryRowContext(ctx, query, team, pipeline).Scan(&selectedTeam, &selected)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return selected == run, err
}
