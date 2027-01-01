package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

type probingManifests struct {
	fakeBlobManifests
	probe func(kind string, digest blob.Digest)
}

func (p probingManifests) ReadBlobManifest(ctx context.Context, team Team, digest blob.Digest) ([]blob.Member, error) {
	p.probe("read", digest)
	return p.fakeBlobManifests.ReadBlobManifest(ctx, team, digest)
}

func (p probingManifests) VerifyBlobManifest(ctx context.Context, team Team, digest blob.Digest, members []blob.Member) error {
	p.probe("verify", digest)
	return p.fakeBlobManifests.VerifyBlobManifest(ctx, team, digest, members)
}

// safety: the fixture database has one connection, so this write completes only outside a transaction.
func probeWithoutTransaction(t *testing.T, s *Store, calls map[string]int) func(string, blob.Digest) {
	return func(kind string, _ blob.Digest) {
		calls[kind]++
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if _, err := s.db.ExecContext(ctx, "UPDATE runs SET pipeline=pipeline WHERE team='a'"); err != nil {
			t.Errorf("%s ran inside a transaction: %v", kind, err)
		}
	}
}

func cacheManifestRequest(intent blob.UploadIntent, manifest blob.Digest, members []blob.Member) blob.CommitRecordRequest {
	request := blobOutputRequest(intent)
	request.Key = blob.RecordKey{Team: "a", Kind: blob.KindDepcache, Scope: blob.Scope{Repo: "gh:1", Ref: assertedRef("main"), Key: fixtureCacheKey}, Name: "modules"}
	request.ManifestDigest = runspec.Optional[blob.Digest]{Set: true, Value: manifest}
	request.Members = members
	return request
}

func TestBlobObjectReadsRunOutsideTransactions(t *testing.T) {
	s, records, intent := blobRecordFixture(t)
	output := blobOutputRequest(intent)
	if _, err := records.CommitRecord(t.Context(), output); err != nil {
		t.Fatal(err)
	}
	manifest := intent
	manifest.Digest = blob.Digest(strings.Repeat("b", 64))
	if _, err := commitTestBlob(t, records.tenant, manifest); err != nil {
		t.Fatal(err)
	}
	members := []blob.Member{{Team: "a", ManifestDigest: manifest.Digest, Digest: intent.Digest, Path: "result", Size: intent.Size, Mode: 0o644}}
	calls := map[string]int{}
	probing := probingManifests{fakeBlobManifests{manifest.Digest: members}, probeWithoutTransaction(t, s, calls)}
	records.manifests = probing
	{
		records := &blobRecords{manifests: probing}
		s.resultRecords = records
	}
	artifacts := blobOutputRequest(manifest)
	artifacts.Key.Kind, artifacts.Members = blob.KindManifest, members
	if _, err := records.CommitRecord(t.Context(), artifacts); err != nil {
		t.Fatal(err)
	}
	cached := cacheManifestRequest(intent, manifest.Digest, members)
	if _, err := records.CommitRecord(t.Context(), cached); err != nil {
		t.Fatal(err)
	}
	if got, err := records.LookupRecord(t.Context(), blob.RecordLookup{Authority: intent.Authority, Key: artifacts.Key}); err != nil || len(got.Members) != 1 {
		t.Fatalf("lookup=%+v,%v", got, err)
	}
	if got, err := records.LookupRecord(t.Context(), blob.RecordLookup{Authority: intent.Authority, Key: cached.Key}); err != nil || !got.Found || len(got.Members) != 1 {
		t.Fatalf("cache=%+v,%v", got, err)
	}
	a := intent.Identity.Attempt.Value
	actor := runstate.Actor{Kind: runstate.ActorHolder, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: intent.Authority.CapabilityRef}, CapabilityPrefix: intent.Authority.CapabilityRef, NodeFence: runspec.NodeFence{RunID: runspec.RunID(a.RunID), NodeID: runspec.NodeID(a.NodeID), Holder: "machine", Generation: runspec.ClaimGeneration(a.Generation)}}
	ref := runspec.NodeRef{RunID: runspec.RunID(a.RunID), NodeID: runspec.NodeID(a.NodeID)}
	report := nodeTransition{Ref: ref, Actor: actor, To: runstate.NodeSuccess, Cause: runstate.CauseReport, SourceAttempt: sourceAttempt(a.Attempt), Extra: transitionExtra{Result: &runstate.NodeResult{Outcome: runstate.NodeSuccess, OutputRecord: &output.Key, ManifestRecord: &artifacts.Key}}}
	if _, err := records.tenant.TransitionNode(t.Context(), report); err != nil {
		t.Fatal(err)
	}
	if calls["verify"] < 2 || calls["read"] < 3 {
		t.Fatalf("object reads not exercised: %v", calls)
	}
}

// A record repointed while its manifest is read is reread, never answered with stale members,
// and one that keeps moving fails rather than answering.
func TestBlobLookupRereadsARepointedManifest(t *testing.T) {
	for _, flapping := range []bool{false, true} {
		s, records, intent := blobRecordFixture(t)
		var digests []blob.Digest
		fake := fakeBlobManifests{}
		for _, c := range "bcdef" {
			object := intent
			object.Digest = blob.Digest(strings.Repeat(string(c), 64))
			if _, err := commitTestBlob(t, records.tenant, object); err != nil {
				t.Fatal(err)
			}
			digests = append(digests, object.Digest)
			fake[object.Digest] = []blob.Member{{Team: "a", ManifestDigest: object.Digest, Digest: intent.Digest, Path: string(c), Size: intent.Size, Mode: 0o644}}
		}
		records.manifests = fake
		for _, digest := range slices.Backward(digests) {
			if _, err := records.CommitRecord(t.Context(), cacheManifestRequest(intent, digest, fake[digest])); err != nil {
				t.Fatal(err)
			}
		}
		records.manifests = probingManifests{fake, func(_ string, read blob.Digest) {
			if i := slices.Index(digests, read); i+1 < len(digests) && (flapping || i == 0) {
				rewriteSchemaExec(t, s.db, "UPDATE blob_records SET manifest_digest=? WHERE kind='depcache'", digests[i+1])
			}
		}}
		hit, err := records.LookupRecord(t.Context(), blob.RecordLookup{Authority: intent.Authority, Key: cacheManifestRequest(intent, digests[0], nil).Key})
		if flapping {
			if err == nil || hit.Found {
				t.Fatalf("moving record answered: %+v", hit)
			}
			continue
		}
		if err != nil || !hit.Found || hit.Record.ManifestDigest.Value != digests[1] || len(hit.Members) != 1 || hit.Members[0].Path != "c" {
			t.Fatalf("repointed record=%+v,%v", hit, err)
		}
	}
}
