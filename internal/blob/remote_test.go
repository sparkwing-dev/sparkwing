package blob

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

type records struct {
	RecordStore
	lookup func(context.Context, RecordLookup) (RecordLookupResult, error)
}

func (r records) LookupRecord(ctx context.Context, q RecordLookup) (RecordLookupResult, error) {
	return r.lookup(ctx, q)
}

func TestRemoteCacheRequiresOptIn(t *testing.T) {
	if _, err := OpenRemoteCache(RemoteCacheOptions{}, nil); err == nil {
		t.Fatal("implicit remote cache")
	}
}

type remoteBody struct {
	io.Reader
	closed bool
	err    error
}

func (b *remoteBody) Close() error { b.closed = true; return b.err }

func TestRemoteDepcacheArchiveIsReadableAfterTrustedLookup(t *testing.T) {
	d := digest("archive")
	s := &signer{transfer: SignedTransfer{Digest: d, Size: 7}}
	bytes := NewSignedStore(SignedStoreOptions{Signer: s, HTTPClient: transfer(func(context.Context, SignedTransfer, io.Reader) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("archive")), nil
	})})
	r := records{lookup: func(_ context.Context, q RecordLookup) (RecordLookupResult, error) {
		if !q.VerifiedDefaultOnly || q.Key.Kind != KindDepcache {
			t.Fatal("unscoped depcache lookup")
		}
		key := q.Key
		key.Team = "team"
		key.Scope.Ref = RefScope{Ref: "main", Verified: true}
		return RecordLookupResult{Found: true, VerifiedDefault: true, Record: Record{Key: key, Digest: d}}, nil
	}}
	cache, err := OpenRemoteCache(RemoteCacheOptions{Profile: "ci", Team: "team", Authority: Authority{CapabilityRef: "user", Principal: "reader", Repo: "gh:123"}, Repo: "gh:123", Records: r}, bytes)
	if err != nil {
		t.Fatal(err)
	}
	key := DepcacheKey{Repo: "gh:123", Ref: RefScope{Ref: "feature"}, Name: "modules", Key: "lock-hash"}
	record, err := cache.Depcache(t.Context(), key, Budget{Deadline: time.Now().Add(time.Minute)})
	if err != nil || record.Digest != d {
		t.Fatalf("depcache=%+v %v", record, err)
	}
	reader, err := cache.Artifact(t.Context(), record.Digest)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(io.Discard, reader)
	_ = reader.Close()
	if err != nil || !reader.Verified() {
		t.Fatalf("archive=%v", err)
	}
}

func TestOwnerAndPublicationReceipts(t *testing.T) {
	owner := identity()
	owner.Kind = UploadOwnerUnit
	owner.Attempt = runspec.Optional[runspec.AttemptIdentity]{}
	owner.Unit = runspec.Optional[UploadUnit]{Set: true, Value: UploadUnit{Kind: UploadPlanUnit, ID: "plan", Generation: 3}}
	a := Authority{Principal: owner.Principal, CapabilityRef: owner.CapabilityRef, Upload: runspec.Optional[UploadIdentity]{Set: true, Value: owner}}
	for _, kind := range []Kind{KindBinary, KindSourceBundle} {
		if err := AuthorizeUpload(a, owner, kind); err != nil {
			t.Fatal(err)
		}
	}
	for _, kind := range []Kind{KindOutput, KindManifest, KindDepcache} {
		if err := AuthorizeUpload(a, owner, kind); !errors.Is(err, ErrDigestNotReadable) {
			t.Fatalf("owner uploaded %s: %v", kind, err)
		}
	}
	bad := owner
	bad.Unit.Value.Generation++
	if err := AuthorizeUpload(a, bad, KindBinary); !errors.Is(err, ErrDigestNotReadable) {
		t.Fatal("owner fence transferred")
	}
	job := identity()
	edge := EdgeRequest{TargetKind: KindOutput, Digest: digest("bytes"), Authority: Authority{Principal: job.Principal, CapabilityRef: job.CapabilityRef, Attempt: job.Attempt}, OwnReceipt: runspec.Optional[Receipt]{Set: true, Value: Receipt{Identity: owner, Digest: digest("bytes")}}}
	if err := AuthorizeEdge(edge); !errors.Is(err, ErrDigestNotReadable) {
		t.Fatal("owner receipt became job authority")
	}
	published := job
	published.Kind = UploadPublication
	a = Authority{Principal: published.Principal, CapabilityRef: published.CapabilityRef, Attempt: published.Attempt, Upload: runspec.Optional[UploadIdentity]{Set: true, Value: published}}
	if err := AuthorizeUpload(a, published, KindOutput); err != nil {
		t.Fatal(err)
	}
	if err := AuthorizeUpload(a, published, KindDepcache); !errors.Is(err, ErrDigestNotReadable) {
		t.Fatal("publication gained cache write")
	}
	bad = published
	bad.Attempt.Value.NodeID = "other"
	if err := AuthorizeUpload(a, bad, KindOutput); !errors.Is(err, ErrDigestNotReadable) {
		t.Fatal("publication gained another job")
	}
}
