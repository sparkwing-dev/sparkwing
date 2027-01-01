package store

import (
	"errors"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
)

func TestBlobRecordsLookupCannotBorrowAnotherRecordsDigestAuthority(t *testing.T) {
	s, records, intent := blobRecordFixture(t)
	request := blobOutputRequest(intent)
	if _, err := records.CommitRecord(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	other := addBlobJob(t, s, intent, "unrelated")
	if _, err := commitTestBlob(t, records.tenant, other); err != nil {
		t.Fatal(err)
	}
	if _, err := records.CommitRecord(t.Context(), blobOutputRequest(other)); err != nil {
		t.Fatal(err)
	}
	if _, err := records.LookupRecord(t.Context(), blob.RecordLookup{Authority: intent.Authority, Key: blobOutputRequest(other).Key}); !errors.Is(err, blob.ErrDigestNotReadable) {
		t.Fatalf("foreign record metadata borrowed readable digest: %v", err)
	}
}

func TestBlobRecordsOwnBinaryLookup(t *testing.T) {
	_, records, intent := blobRecordFixture(t)
	request := blobOutputRequest(intent)
	request.Key.Kind = blob.KindBinary
	if _, err := records.CommitRecord(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	got, err := records.LookupRecord(t.Context(), blob.RecordLookup{Authority: intent.Authority, Key: request.Key})
	if err != nil || !got.Found || got.Record.Digest != intent.Digest {
		t.Fatalf("own binary=%+v: %v", got, err)
	}
}
