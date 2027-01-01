package store

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
)

func TestSharedEmptyUploadReservesOnlyForUnreadableContent(t *testing.T) {
	s, records, owner := blobRecordFixture(t)
	ctx := t.Context()
	tenant := records.tenant
	owner.Digest = blob.Digest(fmt.Sprintf("%x", sha256.Sum256(nil)))
	owner.Size = 0
	reader := addBlobJob(t, s, owner, "consumer")
	producer := addBlobParityReader(t, s, reader, "a", "previous", "gh:1", 2)
	setConsumerSpec := func(run, spec string) {
		t.Helper()
		s.testOnlyExec(t, "UPDATE nodes SET spec_json=? WHERE team='a' AND run_id=? AND node_id='consumer'", []byte(spec), run)
	}
	s.testOnlyExec(t, "UPDATE runs SET pipeline='ci' WHERE team='a' AND id='previous'")
	setConsumerSpec("previous", `{"id":"consumer"}`)
	if _, err := commitTestBlob(t, tenant, producer); err != nil {
		t.Fatal(err)
	}
	cached := blobOutputRequest(producer)
	cached.Key = blob.RecordKey{Team: "a", Kind: blob.KindDepcache, Scope: blob.Scope{Repo: "gh:1", Ref: assertedRef("main")}, Name: "modules"}
	for i := range 256 {
		cached.Key.Scope.Key = fmt.Sprintf("%064x", i)
		if _, err := records.CommitRecord(ctx, cached); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := records.CommitRecord(ctx, blobOutputRequest(producer)); err != nil {
		t.Fatal(err)
	}
	finishBlobRecordJob(t, records, producer)
	if _, err := commitTestBlob(t, tenant, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := records.CommitRecord(ctx, blobOutputRequest(owner)); err != nil {
		t.Fatal(err)
	}
	usage, err := tenant.StorageUsageFor(ctx, "run", StorageMonth(s.now()))
	if err != nil || usage.RunObjects == 0 {
		t.Fatalf("run usage before reservation: %+v, %v", usage, err)
	}
	if err := tenant.SetStorageQuota(ctx, StorageQuota{MaxObjectsPerRun: usage.RunObjects}); err != nil {
		t.Fatal(err)
	}
	reserve := func(id string, intent blob.UploadIntent, want error) {
		t.Helper()
		_, err := tenant.ReserveBlobUpload(ctx, UploadReservationRequest{ID: id, Intent: intent, ExpiresAt: s.now().Add(time.Hour)})
		if !errors.Is(err, want) {
			t.Fatalf("reserve %s: got %v, want %v", id, err, want)
		}
	}
	expire := func() {
		s.testOnlyExec(t, "UPDATE blob_records SET expires_at=? WHERE team='a' AND kind='depcache'", s.now().UnixNano())
	}
	expire()
	reserve("own_receipt", owner, nil)
	finishBlobRecordJob(t, records, owner)
	reserve("no_readable_record", reader, ErrStorageQuota)
	missing := reader
	missing.Digest = blob.Digest(fmt.Sprintf("%x", sha256.Sum256([]byte("missing"))))
	missing.Size = int64(len("missing"))
	reserve("absent_blob", missing, ErrStorageQuota)
	wrongSize := reader
	wrongSize.Size++
	reserve("unreadable_size", wrongSize, ErrStorageQuota)
	setConsumerSpec("run", `{"id":"consumer","deps":["job"]}`)
	reserve("selected_dependency", reader, nil)
	reserve("wrong_size", wrongSize, blob.ErrIntegrity)
	setConsumerSpec("run", `{"id":"consumer"}`)
	reserve("expired_cache", reader, ErrStorageQuota)
	last, err := blob.RecordNamespace(cached.Key)
	if err != nil {
		t.Fatal(err)
	}
	s.testOnlyExec(t, "UPDATE blob_records SET expires_at=NULL WHERE team='a' AND kind='depcache' AND scope=?", last)
	reserve("one_live_cache", reader, nil)
}
