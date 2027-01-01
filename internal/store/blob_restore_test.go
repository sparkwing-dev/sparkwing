package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

func blobRestoreFixture(t *testing.T) (*Store, *blobRecords, blob.UploadIntent) {
	t.Helper()
	s, records, intent := blobRecordFixture(t)
	intent.Authority.Ref = blob.RefFacts{}
	app := runspec.AppFacts{Repository: "acme/repo", Event: "pull_request", RepositoryID: 1, Ref: "refs/heads/feature", SHA: fixtureFeatureSHA, DeliveryKey: "feature-delivery", DefaultBranch: "main", VerifiedAt: time.Unix(1, 0).UTC()}
	pr := runspec.Optional[runspec.PullRequest]{Set: true, Value: runspec.PullRequest{BaseRepo: "gh:1", BaseRef: "release"}}
	verified, err := runspec.AppProvenance(app, pr, "ci")
	if err != nil {
		t.Fatal(err)
	}
	body := sealWith(t, runspec.SealedRequest{Version: 1, Request: runspec.Request{
		Git:         runspec.Git{Ref: app.Ref, SHA: app.SHA, DefaultBranch: runspec.Optional[string]{Set: true, Value: "main"}, App: runspec.Optional[runspec.AppFacts]{Set: true, Value: app}},
		PullRequest: pr,
	}}, verified)
	rewriteSchemaExec(t, s.db, "UPDATE runs SET request_json=? WHERE team='a' AND id='run'", body)
	if err := s.db.QueryRow("SELECT authority_json FROM capabilities WHERE prefix=?", intent.Authority.CapabilityRef).Scan(&body); err != nil {
		t.Fatal(err)
	}
	var record CapabilityRecord
	if err := json.Unmarshal(body, &record); err != nil {
		t.Fatal(err)
	}
	record.Value.Data.ReadRefs = []string{"refs/heads/feature", "refs/heads/release", "refs/heads/main"}
	record.Value.Data.WriteRef = "refs/heads/feature"
	body, err = json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	rewriteSchemaExec(t, s.db, "UPDATE capabilities SET authority_json=?,ref_scope='refs/heads/feature' WHERE prefix=?", body, intent.Authority.CapabilityRef)
	return s, records, intent
}

// safety: planted records exercise persisted provenance independently of the writer's validation.
func plantBlobRestore(t *testing.T, s *Store, records *blobRecords, intent blob.UploadIntent, kind blob.Kind, ref string, facts blob.RefFacts, manifest bool) blob.RecordKey {
	t.Helper()
	return plantBlobRecordAt(t, s, intent, kind, blob.RefScope{Ref: ref, Verified: true}, facts, manifest)
}

func plantBlobRecordAt(t *testing.T, s *Store, intent blob.UploadIntent, kind blob.Kind, scope blob.RefScope, facts blob.RefFacts, manifest bool) blob.RecordKey {
	t.Helper()
	key := blob.RecordKey{Team: "a", Kind: kind, Scope: blob.Scope{Repo: "gh:1", Ref: scope, Key: fixtureCacheKey}, Name: "modules"}
	namespace, err := blob.RecordNamespace(key)
	if err != nil {
		t.Fatal(err)
	}
	record := blob.Record{Key: key, Digest: intent.Digest, Source: intent.Identity, Uploader: "machine", Provenance: blob.ProvenanceLocal, RefFacts: facts, CreatedAt: s.now()}
	if manifest {
		record.ManifestDigest = runspec.Optional[blob.Digest]{Set: true, Value: intent.Digest}
	}
	if err := s.inTx(t.Context(), func(tx *storeTx) error {
		return persistBlobRecordTx(t.Context(), tx, record, namespace, intent.Identity)
	}); err != nil {
		t.Fatal(err)
	}
	return key
}

func restoreFacts(ref string, isDefault bool) blob.RefFacts {
	return blob.RefFacts{Scope: blob.RefScope{Ref: ref, Verified: true}, SHA: ref + "-sha", AppDeliveryKey: ref + "-delivery", DefaultBranch: "refs/heads/main", DefaultBranchVerified: isDefault}
}

func TestBlobRecordsDepcacheRestoreOrderAndVerifiedDefault(t *testing.T) {
	s, records, intent := blobRestoreFixture(t)
	request := blob.DepcacheLookup{Authority: intent.Authority, Key: blob.DepcacheKey{Repo: "gh:1", Ref: blob.RefScope{Ref: "refs/heads/feature", Verified: true}, Name: "modules", Key: fixtureCacheKey}}
	check := func(want blob.RestoreSource) {
		t.Helper()
		hit, err := records.LookupDepcache(t.Context(), request)
		if err != nil || hit.Found != (want != "") || hit.Source != want {
			t.Fatalf("restore=%+v, want %q: %v", hit, want, err)
		}
	}
	plantBlobRestore(t, s, records, intent, blob.KindDepcache, "refs/heads/main", restoreFacts("refs/heads/main", false), false)
	check("")
	plantBlobRestore(t, s, records, intent, blob.KindDepcache, "refs/heads/main", restoreFacts("refs/heads/main", true), false)
	check(blob.RestoreDefaultBranch)
	plantBlobRestore(t, s, records, intent, blob.KindDepcache, "refs/heads/release", restoreFacts("refs/heads/release", false), false)
	check(blob.RestorePRBase)
	plantBlobRestore(t, s, records, intent, blob.KindDepcache, "refs/heads/feature", restoreFacts("refs/heads/feature", false), false)
	check(blob.RestoreOwnRef)
	request.Key.Ref = blob.RefScope{Ref: "refs/heads/main", Verified: true}
	if _, err := records.LookupDepcache(t.Context(), request); !errors.Is(err, blob.ErrDigestNotReadable) {
		t.Fatalf("caller selected default scope: %v", err)
	}
}

func TestBlobFallbackPendingCandidatePrecedesUnusedRecordFailure(t *testing.T) {
	s, records, intent := blobRestoreFixture(t)
	records.manifests = fakeBlobManifests{intent.Digest: nil}
	key := plantBlobRestore(t, s, records, intent, blob.KindDepcache, "refs/heads/feature", restoreFacts("refs/heads/feature", false), true)
	other := intent
	other.Digest = blob.Digest(strings.Repeat("f", 64))
	rewriteSchemaExec(t, s.db, "INSERT INTO blobs(team,digest,size,created_at) VALUES ('a',?,3,1)", other.Digest)
	fallback := plantBlobRestore(t, s, records, other, blob.KindDepcache, "refs/heads/main", restoreFacts("refs/heads/main", true), true)
	namespace, err := blob.RecordNamespace(fallback)
	if err != nil {
		t.Fatal(err)
	}
	rewriteSchemaExec(t, s.db, "UPDATE blob_records SET ref_facts_json=? WHERE kind=? AND scope=?", []byte("invalid"), blob.KindDepcache, namespace)
	hit, err := records.LookupDepcache(t.Context(), blob.DepcacheLookup{Authority: intent.Authority, Key: blob.DepcacheKey{Repo: "gh:1", Ref: key.Scope.Ref, Name: "modules", Key: fixtureCacheKey}})
	if err != nil || !hit.Found || hit.Source != blob.RestoreOwnRef {
		t.Fatalf("pending own-ref depcache lost priority: %+v: %v", hit, err)
	}
}

func TestBlobRecordsFallbackFiltersBeforeReadingManifest(t *testing.T) {
	s, records, intent := blobRestoreFixture(t)
	called := false
	records.manifests = blobManifestFunc(func(context.Context, Team, blob.Digest) ([]blob.Member, error) {
		called = true
		return nil, errors.New("manifest unavailable")
	})
	for _, facts := range []blob.RefFacts{restoreFacts("refs/heads/main", false), restoreFacts("refs/heads/release", false), {Scope: blob.RefScope{Ref: "refs/heads/main", Verified: true}, DefaultBranch: "refs/heads/main", DefaultBranchVerified: true}} {
		plantBlobRestore(t, s, records, intent, blob.KindDepcache, "refs/heads/main", facts, true)
		hit, err := records.LookupDepcache(t.Context(), blob.DepcacheLookup{Authority: intent.Authority, Key: blob.DepcacheKey{Repo: "gh:1", Ref: blob.RefScope{Ref: "refs/heads/feature", Verified: true}, Name: "modules", Key: fixtureCacheKey}})
		if err != nil || hit.Found || called {
			t.Fatalf("excluded fallback read bytes: found=%v called=%v: %v", hit.Found, called, err)
		}
	}
}

func TestBlobRecordsExpiredCacheBudgetsRunCold(t *testing.T) {
	s, records, intent := blobRestoreFixture(t)
	key := plantBlobRestore(t, s, records, intent, blob.KindDepcache, "refs/heads/feature", restoreFacts("refs/heads/feature", false), false)
	budget := blob.Budget{Deadline: s.now().Add(-time.Nanosecond)}
	dep, err := records.LookupDepcache(t.Context(), blob.DepcacheLookup{Authority: intent.Authority, Key: blob.DepcacheKey{Repo: "gh:1", Ref: key.Scope.Ref, Name: "modules", Key: fixtureCacheKey}, Budget: budget})
	if err != nil || dep.Found {
		t.Fatalf("expired depcache budget=%+v: %v", dep, err)
	}
}

func TestBlobRecordsReadSetEnforcesCacheFallbackProvenance(t *testing.T) {
	formerDefault := restoreFacts("refs/heads/release", true)
	formerDefault.DefaultBranch = "refs/heads/release"
	for _, test := range []struct {
		name, ref string
		facts     blob.RefFacts
		allowed   bool
	}{
		{"own", "refs/heads/feature", restoreFacts("refs/heads/feature", false), true},
		{"pr_base", "refs/heads/release", restoreFacts("refs/heads/release", false), true},
		{"pr_base_former_default", "refs/heads/release", formerDefault, true},
		{"unproven_default", "refs/heads/main", restoreFacts("refs/heads/main", false), false},
		{"default", "refs/heads/main", restoreFacts("refs/heads/main", true), true},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, records, intent := blobRestoreFixture(t)
			intent.Digest = blob.Digest(strings.Repeat("b", 64))
			rewriteSchemaExec(t, s.db, "INSERT INTO blobs(team,digest,size,created_at) VALUES ('a',?,3,1)", intent.Digest)
			plantBlobRestore(t, s, records, intent, blob.KindDepcache, test.ref, test.facts, false)
			presence, err := records.tenant.ReadableBlobs(t.Context(), blob.HasManyRequest{Authority: intent.Authority, Digests: []blob.Digest{intent.Digest}})
			if err != nil || (len(presence.Present) == 1) != test.allowed {
				t.Errorf("cache presence=%+v, allowed=%v: %v", presence, test.allowed, err)
			}
			principal := dataAccessAuthority(t, s, intent.Authority.CapabilityRef).Principal
			for _, operation := range []capability.DataOperation{capability.DataDownload, capability.DataRecord} {
				err := records.tenant.CheckDataAccess(t.Context(), capability.Authorized{Principal: principal}, capability.DataTarget{Operation: operation, Digest: string(intent.Digest)})
				if test.allowed && err != nil || !test.allowed && !errors.Is(err, blob.ErrDigestNotReadable) {
					t.Errorf("%s allowed=%v: %v", operation, test.allowed, err)
				}
			}
			request := blobOutputRequest(intent)
			request.Key.Scope.Ref = blob.RefScope{Ref: "refs/heads/feature", Verified: true}
			_, err = records.CommitRecord(t.Context(), request)
			if test.allowed && err != nil || !test.allowed && !errors.Is(err, blob.ErrDigestNotReadable) {
				t.Fatalf("cache reference commit allowed=%v: %v", test.allowed, err)
			}
		})
	}
}

// A verified default-branch run reads its own branch scope only where the record
// carries default-branch evidence too: a verified push to a branch named main
// before it became the default, or a merged pull request's run, writes there
// without it.
func TestVerifiedDefaultReaderRequiresDefaultEvidenceInItsOwnScope(t *testing.T) {
	s, records, intent := blobRecordFixture(t)
	intent.Authority.Ref = blob.RefFacts{}
	app := runspec.AppFacts{Repository: "acme/repo", Event: "push", RepositoryID: 1, Ref: "refs/heads/main", SHA: fixtureFeatureSHA, DeliveryKey: "main-delivery", DefaultBranch: "main", DefaultBranchPush: true, VerifiedAt: time.Unix(1, 0).UTC()}
	verified, err := runspec.AppProvenance(app, runspec.Optional[runspec.PullRequest]{}, "ci")
	if err != nil || verified.Trust() != runspec.TrustVerifiedDefault {
		t.Fatalf("fixture provenance %v: %v", verified.Trust(), err)
	}
	body := sealWith(t, runspec.SealedRequest{Version: 1, Request: runspec.Request{
		Git: runspec.Git{Ref: app.Ref, SHA: app.SHA, DefaultBranch: runspec.Optional[string]{Set: true, Value: "main"}, App: runspec.Optional[runspec.AppFacts]{Set: true, Value: app}},
	}}, verified)
	rewriteSchemaExec(t, s.db, "UPDATE runs SET request_json=? WHERE team='a' AND id='run'", body)
	if err := s.db.QueryRow("SELECT authority_json FROM capabilities WHERE prefix=?", intent.Authority.CapabilityRef).Scan(&body); err != nil {
		t.Fatal(err)
	}
	var record CapabilityRecord
	if err := json.Unmarshal(body, &record); err != nil {
		t.Fatal(err)
	}
	record.Value.Data.ReadRefs, record.Value.Data.WriteRef = []string{"refs/heads/main"}, "refs/heads/main"
	if body, err = json.Marshal(record); err != nil {
		t.Fatal(err)
	}
	rewriteSchemaExec(t, s.db, "UPDATE capabilities SET authority_json=?,ref_scope='refs/heads/main' WHERE prefix=?", body, intent.Authority.CapabilityRef)
	request := blob.DepcacheLookup{Authority: intent.Authority, Key: blob.DepcacheKey{Repo: "gh:1", Ref: blob.RefScope{Ref: "refs/heads/main", Verified: true}, Name: "modules", Key: fixtureCacheKey}}
	plantBlobRestore(t, s, records, intent, blob.KindDepcache, "refs/heads/main", restoreFacts("refs/heads/main", false), false)
	if hit, err := records.LookupDepcache(t.Context(), request); err != nil || hit.Found {
		t.Fatalf("verified main restored a record without default-branch evidence: %+v %v", hit, err)
	}
	plantBlobRestore(t, s, records, intent, blob.KindDepcache, "refs/heads/main", restoreFacts("refs/heads/main", true), false)
	if hit, err := records.LookupDepcache(t.Context(), request); err != nil || !hit.Found {
		t.Fatalf("verified main missed its own default-branch record: %+v %v", hit, err)
	}
}
