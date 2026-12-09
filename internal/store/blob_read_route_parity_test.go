package store

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func TestBlobReadRoutesMatchLegacy(t *testing.T) {
	s, records, owner := blobRecordFixture(t)
	checkBlobReadRoutesMatchLegacy(t, s, records, owner)
}

func TestSQLiteJobBlobReadWitnesses(t *testing.T) {
	for _, tc := range []struct {
		kind         blob.Kind
		owner, other blob.EdgeKind
	}{
		{blob.KindMemo, blob.EdgeMemoScope, ""},
		{blob.KindDepcache, blob.EdgeMemoScope, blob.EdgeMemoScope},
		{blob.KindBinary, blob.EdgeOwnUpload, ""},
		{blob.KindSourceBundle, blob.EdgeOwnUpload, ""},
		{blob.KindManifest, blob.EdgeMemoHit, ""},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			s, records, owner := blobRecordFixture(t)
			other := addBlobJob(t, s, owner, "consumer")
			req := blobOutputRequest(owner)
			req.Key.Kind = tc.kind
			switch tc.kind {
			case blob.KindMemo:
				req.Key.Name, req.Key.Scope.Key = "output", fixtureMemoHash
			case blob.KindDepcache:
				req.Key = blob.RecordKey{Team: "a", Kind: tc.kind, Name: "modules", Scope: blob.Scope{
					Repo: "gh:1", Ref: assertedRef("main"), Key: "v1",
				}}
			case blob.KindManifest:
				req = blobReadManifestRequest(t, records, owner)
			}
			if _, err := records.CommitRecord(t.Context(), req); err != nil {
				t.Fatal(err)
			}
			if tc.kind == blob.KindMemo {
				checkSQLiteJobBlobRead(t, s, owner, "")
				activateMemoFixture(t, s)
			}
			checkSQLiteJobBlobRead(t, s, owner, tc.owner)
			checkSQLiteJobBlobRead(t, s, other, tc.other)
		})
	}
}

func TestSQLiteJobBlobReadParentPrepared(t *testing.T) {
	s, _, owner := blobRecordFixture(t)
	other := addBlobJob(t, s, owner, "consumer")
	child := addBlobParityReader(t, s, other, "a", "child", "gh:1", 2)
	sha := strings.Repeat("a", 40)
	s.testOnlyExec(t, `UPDATE runs SET request_json=CAST(json_set(request_json,'$.request.git.sha',?,
'$.request.git.repository.key','gh:1','$.request.source.ref',?,'$.request.pipeline',pipeline) AS BLOB) WHERE team='a'`, sha, sha)
	s.testOnlyExec(t, `UPDATE runs SET request_json=CAST(json_set(request_json,'$.request.lineage.parent_run_id','run') AS BLOB) WHERE team='a' AND id='child'`)
	ctx := t.Context()
	if err := s.inTxOnce(ctx, func(tx *storeTx) error {
		a, err := resolveBlobAuthorityTx(ctx, tx, "a", owner.Authority, capability.DataRead)
		if err != nil {
			return err
		}
		key := blob.PreparedRecordKey("a", "run", "gh:1", "ci")
		scope, err := blob.RecordNamespace(key)
		if err != nil {
			return err
		}
		source := blob.UploadIdentity{
			Kind: blob.UploadOwnerUnit, Team: "a", RunID: "run", Principal: "launcher", CapabilityRef: "plan-claim",
			Unit: runspec.Optional[blob.UploadUnit]{Set: true, Value: blob.UploadUnit{Kind: blob.UploadPlanUnit, ID: "run", Generation: 1}},
		}
		record := blob.Record{
			Key: key, Digest: owner.Digest, Source: source, RefFacts: a.preparedFacts,
			Uploader: source.Principal, Provenance: blob.ProvenanceLocal, CreatedAt: tx.now(ctx),
		}
		return persistBlobRecordTx(ctx, tx, record, scope, source, nil)
	}); err != nil {
		t.Fatal(err)
	}
	checkSQLiteJobBlobRead(t, s, child, blob.EdgePrepared)
	s.testOnlyExec(t, `UPDATE runs SET request_json=CAST(json_set(request_json,'$.request.source.ref',?) AS BLOB) WHERE team='a' AND id='child'`, strings.Repeat("b", 40))
	checkSQLiteJobBlobRead(t, s, child, "")
}

func checkSQLiteJobBlobRead(t *testing.T, s *Store, reader blob.UploadIntent, want blob.EdgeKind) {
	t.Helper()
	ctx := t.Context()
	if err := s.inTxOnce(ctx, func(tx *storeTx) error {
		a, err := resolveBlobAuthorityTx(ctx, tx, "a", reader.Authority, capability.DataRead)
		if err != nil {
			return err
		}
		var spec nodewire.JobSpec
		if tx.dialect != DialectSQLite || a.source.Kind != blob.UploadJob || json.Unmarshal(a.jobSpec, &spec) != nil {
			t.Fatal("fixture must exercise the SQLite job query")
		}
		all, err := blobReadSetTx(ctx, tx, a, reader.Digest)
		if err != nil {
			return err
		}
		if want == "" && len(all.Edges) != 0 || want != "" && (len(all.Edges) != 1 || all.Edges[0].Kind != want) {
			t.Fatalf("canonical edges %v, want %q", all.Edges, want)
		}
		first, err := firstBlobReadEdgeTx(ctx, tx, a, reader.Digest)
		if err == nil && (first.Reader != all.Reader || !slices.Equal(first.Edges, all.Edges)) {
			t.Fatalf("first edge %v, canonical %v", first, all)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func CheckPostgresBlobReadRoutesMatchLegacyForTest(t *testing.T, s *Store) {
	t.Helper()
	s, records, owner := postgresBlobRecordFixture(t, s)
	checkBlobReadRoutesMatchLegacy(t, s, records, owner)
}

func blobReadManifestRequest(t *testing.T, records *blobRecords, owner blob.UploadIntent) blob.CommitRecordRequest {
	t.Helper()
	manifest := blobOutputRequest(owner)
	manifest.Digest = blob.Digest(strings.Repeat("b", 64))
	manifest.Key.Kind = blob.KindManifest
	member := blob.Member{Team: "a", ManifestDigest: manifest.Digest, Digest: owner.Digest, Path: "bin/run", Mode: 0o755, Size: owner.Size}
	manifest.Members = []blob.Member{member}
	records.manifests = fakeBlobManifests{manifest.Digest: manifest.Members}
	upload := owner
	upload.Digest = manifest.Digest
	if _, err := commitTestBlob(t, records.tenant, upload); err != nil {
		t.Fatal(err)
	}
	return manifest
}

func checkBlobReadRoutesMatchLegacy(t *testing.T, s *Store, records *blobRecords, owner blob.UploadIntent) {
	t.Helper()
	ctx := t.Context()
	other := addBlobJob(t, s, owner, "consumer")
	output := blobOutputRequest(owner)
	manifest := blobReadManifestRequest(t, records, owner)
	memo := output
	memo.Key.Kind, memo.Key.Name, memo.Key.Scope.Key = blob.KindMemo, "output", strings.Repeat("e", 64)
	depcache := output
	depcache.Key = blob.RecordKey{Team: "a", Kind: blob.KindDepcache, Name: "modules", Scope: blob.Scope{
		Repo: "gh:1", Ref: assertedRef("main"), Key: "v1",
	}}
	for _, request := range []blob.CommitRecordRequest{output, manifest, memo, depcache} {
		if _, err := records.CommitRecord(ctx, request); err != nil {
			t.Fatal(err)
		}
	}

	presenceAndReservation := func(t *testing.T, intent blob.UploadIntent, readable bool) {
		t.Helper()
		ctx := t.Context()
		err := s.inTxOnce(ctx, func(tx *storeTx) error {
			request := blob.HasManyRequest{Authority: intent.Authority, Digests: []blob.Digest{
				intent.Digest, intent.Digest, blob.Digest(strings.Repeat("c", 64)),
			}}
			old, err := legacyReadableBlobsTx(ctx, tx, "a", request)
			if err != nil {
				return err
			}
			got, err := readableBlobsTx(ctx, tx, "a", request)
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(got, old) || (len(got.Present) == 1) != readable {
				t.Fatalf("presence want readable %t: legacy %+v, current %+v", readable, old, got)
			}
			a, err := resolveBlobAuthorityTx(ctx, tx, "a", intent.Authority, capability.DataWrite)
			if err != nil {
				return err
			}
			oldBytes, oldObjects, err := legacyBlobUploadReservationSizeTx(ctx, tx, "a", a, intent)
			if err != nil {
				return err
			}
			bytes, objects, err := blobUploadReservationSizeTx(ctx, tx, "a", a, intent)
			if err != nil {
				return err
			}
			if bytes != oldBytes || objects != oldObjects || (objects == 0) != readable {
				t.Fatalf("reservation want readable %t: legacy (%d, %d), current (%d, %d)", readable, oldBytes, oldObjects, bytes, objects)
			}
			if readable {
				wrongSize := intent
				wrongSize.Size++
				_, _, oldErr := legacyBlobUploadReservationSizeTx(ctx, tx, "a", a, wrongSize)
				_, _, err := blobUploadReservationSizeTx(ctx, tx, "a", a, wrongSize)
				if !errors.Is(oldErr, blob.ErrIntegrity) || !errors.Is(err, blob.ErrIntegrity) {
					t.Fatalf("reservation integrity: legacy %v, current %v", oldErr, err)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	lookup := func(t *testing.T, reader blob.UploadIntent, key blob.RecordKey, found bool) {
		t.Helper()
		ctx := t.Context()
		request := blob.RecordLookup{Authority: reader.Authority, Key: key}
		var old blob.RecordLookupResult
		oldErr := withBlobIO(ctx, func(reads *blobIO) error {
			return s.inTxOnce(ctx, func(tx *storeTx) error {
				tx.blobIO = reads
				a, err := resolveBlobAuthorityTx(ctx, tx, "a", reader.Authority, capability.DataRead)
				if err != nil {
					return err
				}
				old, err = records.legacyLookupRecordTx(ctx, tx, a, request)
				return err
			})
		})
		got, err := records.LookupRecord(ctx, request)
		if (oldErr == nil) != (err == nil) || got.Found != found || old.Found != found {
			t.Fatalf("lookup %s want found %t: legacy found %t, %v; current found %t, %v", key.Kind, found, old.Found, oldErr, got.Found, err)
		}
		if err != nil && (!errors.Is(oldErr, blob.ErrDigestNotReadable) || !errors.Is(err, blob.ErrDigestNotReadable)) {
			t.Fatalf("lookup unexpected denial: legacy %v, current %v", oldErr, err)
		}
		if !reflect.DeepEqual(blobEdgeCounts(old.ReadSet), blobEdgeCounts(got.ReadSet)) || !reflect.DeepEqual(old.Members, got.Members) {
			t.Fatalf("lookup legacy edges %+v, members %+v; current edges %+v, members %+v", old.ReadSet, old.Members, got.ReadSet, got.Members)
		}
	}

	t.Run("pending memo", func(t *testing.T) { lookup(t, owner, memo.Key, false) })
	s.testOnlyExec(t, "UPDATE blob_records SET run_id=NULL WHERE team='a' AND kind='memo'")
	t.Run("settled memo", func(t *testing.T) { lookup(t, owner, memo.Key, true) })
	t.Run("depcache", func(t *testing.T) { lookup(t, owner, depcache.Key, true) })
	t.Run("own receipt", func(t *testing.T) { presenceAndReservation(t, owner, true) })
	t.Run("sufficient edge before missing producer", func(t *testing.T) {
		checkBlobReadMissingProducer(t, s, owner, other)
	})
	notReadable := other
	notReadable.Digest = manifest.Digest
	t.Run("unrelated candidate", func(t *testing.T) {
		presenceAndReservation(t, notReadable, false)
		lookup(t, other, manifest.Key, false)
	})
	finishBlobRecordJob(t, records, owner)
	manifestKey, err := json.Marshal(manifest.Key)
	if err != nil {
		t.Fatal(err)
	}
	s.testOnlyExec(t, "UPDATE nodes SET manifest_record=? WHERE team='a' AND run_id='run' AND node_id='job'", manifestKey)
	s.testOnlyExec(t, "UPDATE nodes SET spec_json=? WHERE team='a' AND run_id='run' AND node_id='consumer'", []byte(`{"id":"consumer","deps":["job"]}`))
	t.Run("selected dependency with manifest member", func(t *testing.T) {
		presenceAndReservation(t, notReadable, true)
		lookup(t, other, output.Key, true)
		lookup(t, other, manifest.Key, true)
	})
	checkBlobReadAlternateActors(t, s, records, owner, other)
}

func blobEdgeCounts(set blob.ReadSet) map[blob.ReadEdge]int {
	counts := map[blob.ReadEdge]int{}
	for _, edge := range set.Edges {
		counts[edge]++
	}
	return counts
}

func checkBlobReadAlternateActors(t *testing.T, s *Store, records *blobRecords, owner, other blob.UploadIntent) {
	t.Helper()
	preparedKey := blob.PreparedRecordKey("a", "run", "gh:1", "ci")
	namespace, err := blob.RecordNamespace(preparedKey)
	if err != nil {
		t.Fatal(err)
	}
	s.testOnlyExec(t, `INSERT INTO blob_records(team,kind,scope,name,digest,run_id,repo_key,ref_scope,uploader_principal,provenance,
source_identity_json,source_kind,source_run_id,verified_ref,verified_default_branch,ref_facts_json,pipeline,created_at)
SELECT team,'prepared',?,'pipeline',digest,run_id,repo_key,ref_scope,uploader_principal,provenance,
source_identity_json,source_kind,source_run_id,verified_ref,verified_default_branch,ref_facts_json,pipeline,created_at
FROM blob_records WHERE team='a' AND run_id='run' AND kind='output'`, namespace)
	verified := blob.RefFacts{
		Scope: blob.RefScope{Ref: "main", Verified: true}, DefaultBranch: "main",
		DefaultBranchVerified: true, AppDeliveryKey: "fixture", SHA: strings.Repeat("a", 40),
	}
	facts, err := json.Marshal(verified)
	if err != nil {
		t.Fatal(err)
	}
	s.testOnlyExec(t, "UPDATE blob_records SET ref_scope=?,verified_ref=1,verified_default_branch=1,source_sha=?,ref_facts_json=? WHERE team='a' AND kind='depcache'",
		verified.Scope.CapabilityScope(), verified.SHA, facts)
	if err := s.inTxOnce(t.Context(), func(tx *storeTx) error {
		ctx := t.Context()
		a, err := resolveBlobAuthorityTx(ctx, tx, "a", other.Authority, capability.DataRead)
		if err != nil {
			return err
		}
		a.authority.Attempt = runspec.Optional[runspec.AttemptIdentity]{}
		a.source.Attempt = runspec.Optional[runspec.AttemptIdentity]{}
		a.source.Kind = blob.UploadOwnerUnit

		remote := a
		data := *a.capability.Data
		data.Use = capability.DataRemoteCache
		data.ReadRefs = []string{verified.Scope.CapabilityScope()}
		remote.capability.Data = &data
		remote.source = blob.UploadIdentity{}

		eval := a
		eval.capability.Unit = capability.UnitEval
		eval.source.Unit = runspec.Optional[blob.UploadUnit]{Set: true, Value: blob.UploadUnit{
			Kind: blob.UploadEvalUnit, ID: "eval", Generation: 1, Source: owner.Identity.Attempt,
		}}
		plan := a
		plan.capability.Unit = capability.UnitPlan
		plan.source.Unit = runspec.Optional[blob.UploadUnit]{Set: true, Value: blob.UploadUnit{
			Kind: blob.UploadPlanUnit, ID: "plan", Generation: 1,
		}}
		plan.authority.Upload = runspec.Optional[blob.UploadIdentity]{Set: true, Value: plan.source}

		for _, tc := range []struct {
			name  string
			actor blobActor
			want  blob.EdgeKind
		}{
			{"remote cache", remote, blob.EdgeMemoScope},
			{"owner eval source", eval, blob.EdgeDependency},
			{"owner plan mixed edges", plan, blob.EdgePrepared},
		} {
			old, err := legacyBlobReadSetTx(ctx, tx, tc.actor, owner.Digest)
			if err != nil {
				return err
			}
			got, err := blobReadSetTx(ctx, tx, tc.actor, owner.Digest)
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(blobEdgeCounts(old), blobEdgeCounts(got)) {
				t.Fatalf("%s: legacy edges %+v, current edges %+v", tc.name, old.Edges, got.Edges)
			}
			found := false
			for _, edge := range got.Edges {
				found = found || edge.Kind == tc.want
			}
			if !found {
				t.Fatalf("%s: missing %s in %+v", tc.name, tc.want, got.Edges)
			}
		}
		old := records.legacyAuthorizeDigestTx(ctx, tx, plan, blob.KindPrepared, owner.Digest)
		got := records.authorizeDigestTx(ctx, tx, plan, blob.KindPrepared, owner.Digest)
		if old != nil || got != nil {
			t.Fatalf("prepared edge must authorize despite other edge kinds: legacy %v, current %v", old, got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func checkBlobReadMissingProducer(t *testing.T, s *Store, owner, other blob.UploadIntent) {
	t.Helper()
	source, err := json.Marshal(other.Identity)
	if err != nil {
		t.Fatal(err)
	}
	s.testOnlyExec(t, `INSERT INTO blob_records(team,kind,scope,name,digest,run_id,node_id,attempt,generation,repo_key,ref_scope,
uploader_principal,provenance,source_identity_json,source_kind,source_run_id,source_node_id,source_attempt,source_generation,
verified_ref,verified_default_branch,source_sha,ref_facts_json,pipeline,created_at)
SELECT team,kind,scope,'missing-producer',digest,run_id,'missing',attempt,generation,repo_key,ref_scope,
uploader_principal,provenance,?,source_kind,source_run_id,'missing',source_attempt,source_generation,
verified_ref,verified_default_branch,source_sha,ref_facts_json,pipeline,created_at
FROM blob_records WHERE team='a' AND run_id='run' AND kind='output' AND name='result'`, source)
	defer s.testOnlyExec(t, "DELETE FROM blob_records WHERE team='a' AND kind='output' AND name='missing-producer'")
	if err := s.inTxOnce(t.Context(), func(tx *storeTx) error {
		ctx := t.Context()
		a, err := resolveBlobAuthorityTx(ctx, tx, "a", owner.Authority, capability.DataRead)
		if err != nil {
			return err
		}
		_, oldErr := legacyBlobReadSetTx(ctx, tx, a, owner.Digest)
		_, fullErr := blobReadSetTx(ctx, tx, a, owner.Digest)
		first, err := firstBlobReadEdgeTx(ctx, tx, a, owner.Digest)
		if !errors.Is(oldErr, ErrNotFound) || !errors.Is(fullErr, ErrNotFound) || err != nil || len(first.Edges) != 1 {
			t.Fatalf("missing producer: legacy %v, full %v, first %+v, %v", oldErr, fullErr, first.Edges, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
