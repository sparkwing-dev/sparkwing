package store

import (
	"math/rand"
	"strings"
	"testing"
	"testing/quick"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/quicktest"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

func TestBlobRecordsReplayNormalizesOptionalMetadata(t *testing.T) {
	for _, kind := range []blob.Kind{blob.KindOutput, blob.KindManifest} {
		t.Run(string(kind), func(t *testing.T) {
			property := func(unused string) bool {
				s, records, intent := blobRecordFixture(t)
				path := blobAccountingDiskStore(t, s)
				records.manifests = fakeBlobManifests{intent.Digest: nil}
				request := blobOutputRequest(intent)
				request.Key.Kind = kind
				request.ManifestDigest = runspec.Optional[blob.Digest]{Value: blob.Digest(unused)}
				first, err := records.CommitRecord(t.Context(), request)
				if err != nil {
					t.Logf("first commit: %v", err)
					return false
				}
				if first.ManifestDigest != (runspec.Optional[blob.Digest]{}) {
					t.Logf("absent manifest retained a value: %+v", first.ManifestDigest)
					return false
				}
				if err := s.db.Close(); err != nil {
					t.Fatal(err)
				}
				s.db = blobAccountingDB(t, path)
				request.ManifestDigest = runspec.Optional[blob.Digest]{}
				replayed, err := records.CommitRecord(t.Context(), request)
				if err != nil || replayed != first {
					t.Logf("replay=%+v first=%+v: %v", replayed, first, err)
					return false
				}
				request.Digest = blob.Digest(strings.Repeat("f", 64))
				_, err = records.CommitRecord(t.Context(), request)
				if err == nil {
					t.Log("a record was rewritten with a digest nothing uploaded")
					return false
				}
				request.Digest = first.Digest
				got, err := records.LookupRecord(t.Context(), blob.RecordLookup{Authority: intent.Authority, Key: request.Key})
				if err != nil || !got.Found || got.Record != first {
					t.Logf("record changed after refusal: %+v: %v", got, err)
					return false
				}
				rewriteSchemaCount(t, s.db, "blob_records", 1)
				return true
			}
			if err := quick.Check(property, quicktest.Config(&quick.Config{MaxCount: 48, Rand: rand.New(rand.NewSource(625019))})); err != nil {
				t.Fatal(err)
			}
		})
	}
}
