package store

import (
	"context"
	"errors"
	"slices"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"

	protolimits "github.com/sparkwing-dev/sparkwing/sparkwing/protocol/limits"
)

func (r *blobRecords) LookupRecord(ctx context.Context, request blob.RecordLookup) (hit blob.RecordLookupResult, err error) {
	err = withBlobIO(ctx, func(reads *blobIO) error {
		hit, err = r.lookupRecord(ctx, request, reads)
		return err
	})
	return hit, err
}

func (r *blobRecords) lookupRecord(ctx context.Context, request blob.RecordLookup, reads *blobIO) (blob.RecordLookupResult, error) {
	tx, err := r.tenant.s.beginTx(ctx)
	if err != nil {
		return blob.RecordLookupResult{}, err
	}
	defer rollbackOrLog(tx)
	tx.blobIO = reads
	a, err := resolveBlobAuthorityTx(ctx, tx, r.tenant.team, request.Authority, capability.DataRead)
	if err != nil {
		return blob.RecordLookupResult{}, err
	}
	hit, err := r.selectRecordTx(ctx, tx, a, request)
	if err != nil {
		return hit, err
	}
	if err := tx.checkBlobBudget(ctx, request.Budget); err != nil {
		return blob.RecordLookupResult{}, err
	}
	return hit, tx.Commit()
}

func (r *blobRecords) selectRecordTx(ctx context.Context, tx *storeTx, a blobActor, request blob.RecordLookup) (blob.RecordLookupResult, error) {
	if a.capability.Data.Use == capability.DataRemoteCache {
		request.VerifiedDefaultOnly = true
	}
	if request.VerifiedDefaultOnly && request.Key.Scope.Ref == (blob.RefScope{}) {
		var pending error
		for _, ref := range a.capability.Data.ReadRefs {
			request.Key.Scope.Ref = blob.RefScope{Ref: ref, Verified: true}
			hit, err := r.lookupRecordTx(ctx, tx, a, request)
			if errors.Is(err, errBlobIOPending) {
				pending = err
				continue
			}
			if err != nil || hit.Found {
				if pending != nil {
					return blob.RecordLookupResult{}, pending
				}
				return hit, err
			}
		}
		return blob.RecordLookupResult{}, pending
	}
	return r.lookupRecordTx(ctx, tx, a, request)
}

func (r *blobRecords) lookupRecordTx(ctx context.Context, tx *storeTx, a blobActor, request blob.RecordLookup) (blob.RecordLookupResult, error) {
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
		inherited, err := r.lookupRecordTx(ctx, tx, a, request)
		if inherited.Found {
			inherited.Record.Key = key
			inherited.PreparedParent = true
		}
		return inherited, err
	}
	// safety: v0.99.0 accepted an expiry on any record write, so a stored row may carry one.
	if !found || (record.ExpiresAt.Set && !record.Pinned && !record.ExpiresAt.Value.After(tx.now(ctx))) {
		return result, nil
	}
	// safety: a verified default-branch reader shares its ref with merged pull requests and with pushes made
	// before a rename, so it takes cache records only when they carry the same default-branch evidence.
	if request.VerifiedDefaultOnly || a.authority.Ref.DefaultBranchVerified && key.Kind == blob.KindDepcache {
		facts := record.RefFacts
		if !record.VerifiedDefault() || (a.authority.Ref.DefaultBranch != "" && facts.Scope.Ref != a.authority.Ref.DefaultBranch) {
			return result, nil
		}
	}
	if err := blobRecordReadableTx(ctx, tx, a, key, namespace); err != nil {
		return result, err
	}
	if err := r.authorizeDigestTx(ctx, tx, a, key.Kind, record.Digest); err != nil {
		return result, err
	}
	if key.Kind == blob.KindOutput {
		size, err := requireBlobTx(ctx, tx, r.tenant.team, record.Digest)
		if err != nil {
			return result, err
		}
		if size > protolimits.NodeOutputBytes {
			return result, blob.ErrIntegrity
		}
	}
	if record.ManifestDigest.Set {
		if err := r.authorizeDigestTx(ctx, tx, a, key.Kind, record.ManifestDigest.Value); err != nil {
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
		set, err := blobReadSetTx(ctx, tx, a, digest)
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

func (r *blobRecords) readMembers(ctx context.Context, tx *storeTx, record blob.Record) ([]blob.Member, error) {
	manifest := record.ManifestDigest
	if record.Key.Kind == blob.KindManifest {
		manifest = runspec.Optional[blob.Digest]{Set: true, Value: record.Digest}
	}
	if !manifest.Set {
		return nil, nil
	}
	if r.manifests == nil {
		return nil, authorityError(hosterr.Unavailable, "verified manifest reader is not configured")
	}
	members, err := tx.blobIO.read("read:"+string(manifest.Value), func(ctx context.Context) ([]blob.Member, error) {
		return r.manifests.ReadBlobManifest(ctx, r.tenant.team, manifest.Value)
	})
	if err != nil {
		return nil, err
	}
	expected := map[blob.Digest]bool{}
	for _, m := range members {
		if m.Team != string(r.tenant.team) || m.ManifestDigest != manifest.Value {
			return nil, blob.ErrIntegrity
		}
		size, err := requireBlobTx(ctx, tx, r.tenant.team, m.Digest)
		if err != nil {
			return nil, err
		}
		if size != m.Size {
			return nil, blob.ErrIntegrity
		}
		expected[m.Digest] = true
	}
	rows, err := tx.queryContext(ctx, "SELECT member_digest FROM blob_members WHERE team=? AND manifest_digest=?", r.tenant.team, manifest.Value)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var digest blob.Digest
		if err := rows.Scan(&digest); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		if !expected[digest] {
			return nil, errors.Join(blob.ErrIntegrity, rows.Close())
		}
		delete(expected, digest)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	if len(expected) != 0 {
		return nil, blob.ErrIntegrity
	}
	return members, nil
}

func (r *blobRecords) LookupDepcache(ctx context.Context, request blob.DepcacheLookup) (hit blob.DepcacheHit, err error) {
	err = withBlobIO(ctx, func(reads *blobIO) error {
		hit, err = r.lookupDepcache(ctx, request, reads)
		return err
	})
	if blob.IsCacheMiss(err) {
		return blob.DepcacheHit{}, nil
	}
	return hit, err
}

func (r *blobRecords) lookupDepcache(ctx context.Context, request blob.DepcacheLookup, reads *blobIO) (blob.DepcacheHit, error) {
	result := blob.DepcacheHit{}
	tx, err := r.tenant.s.beginTx(ctx)
	if err != nil {
		return result, err
	}
	defer rollbackOrLog(tx)
	tx.blobIO = reads
	a, err := resolveBlobAuthorityTx(ctx, tx, r.tenant.team, request.Authority, capability.DataRead)
	if err != nil {
		return result, err
	}
	if request.Key.Repo != a.authority.Repo || !blobCacheRepositoryAllowed(a, blob.KindDepcache) || (a.capability.Data.Use != capability.DataRemoteCache && request.Key.Ref != a.authority.Ref.Scope) {
		return result, blob.ErrDigestNotReadable
	}
	type fallback struct {
		ref    blob.RefScope
		source blob.RestoreSource
	}
	refs := []fallback{{a.authority.Ref.Scope, blob.RestoreOwnRef}}
	if writer, ok := blob.WriterDefault(a.authority.Ref.Scope, a.capability.Data.ReadRefs); ok {
		refs = append(refs, fallback{writer, blob.RestoreWriterDefault})
	}
	if a.authority.Ref.PullRequestBase.Set {
		refs = append(refs, fallback{blob.RefScope{Ref: a.authority.Ref.PullRequestBase.Value, Verified: true}, blob.RestorePRBase})
	}
	if a.authority.Ref.DefaultBranch != "" {
		refs = append(refs, fallback{blob.RefScope{Ref: a.authority.Ref.DefaultBranch, Verified: true}, blob.RestoreDefaultBranch})
	}
	if a.capability.Data.Use == capability.DataRemoteCache {
		refs = nil
		for _, ref := range a.capability.Data.ReadRefs {
			refs = append(refs, fallback{blob.RefScope{Ref: ref, Verified: true}, blob.RestoreDefaultBranch})
		}
	}
	var pending error
	for _, fallback := range refs {
		if !slices.Contains(a.capability.Data.ReadRefs, fallback.ref.CapabilityScope()) {
			continue
		}
		if err := tx.checkBlobBudget(ctx, request.Budget); err != nil {
			return result, err
		}
		key := blob.RecordKey{Team: string(r.tenant.team), Kind: blob.KindDepcache, Scope: blob.Scope{Repo: a.authority.Repo, Ref: fallback.ref, Key: request.Key.Key}, Name: request.Key.Name}
		hit, err := r.lookupRecordTx(ctx, tx, a, blob.RecordLookup{Key: key, VerifiedDefaultOnly: fallback.source == blob.RestoreDefaultBranch})
		if errors.Is(err, errBlobIOPending) {
			pending = err
			continue
		}
		if blob.IsCacheMiss(err) {
			continue
		}
		if err != nil {
			if pending != nil {
				return result, pending
			}
			return result, err
		}
		if !hit.Found || !depcacheFallbackFacts(fallback.source, fallback.ref, hit.Record.RefFacts) {
			continue
		}
		if pending != nil {
			return result, pending
		}
		if err := tx.checkBlobBudget(ctx, request.Budget); err != nil {
			return blob.DepcacheHit{}, err
		}
		result = blob.DepcacheHit{Found: true, Record: hit.Record, Source: fallback.source, ReadSet: hit.ReadSet}
		return result, tx.Commit()
	}
	if pending != nil {
		return result, pending
	}
	return result, tx.Commit()
}

// safety: a fallback keeps only records whose sealed facts match its source: the
// writer's own default-branch scope, or verified evidence for the PR base and default branch.
func depcacheFallbackFacts(source blob.RestoreSource, ref blob.RefScope, facts blob.RefFacts) bool {
	switch source {
	case blob.RestoreOwnRef:
		return true
	case blob.RestoreWriterDefault:
		return facts.Scope == ref
	}
	return facts.Scope.Verified
}
