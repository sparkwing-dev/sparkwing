package blob

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func FuzzRemoteCacheSelectsServerDefaultRef(f *testing.F) {
	for _, ref := range []string{"", "main", "feature/x", "manual:main", "../main", "main\x00other"} {
		f.Add(ref, false, true)
		f.Add(ref, true, true)
		f.Add(ref, true, false)
	}
	f.Fuzz(func(t *testing.T, ref string, verified, attested bool) {
		authority := Authority{CapabilityRef: "user", Principal: Principal("reader:" + ref), Repo: "gh:123"}
		d := digest("cached")
		store := NewSignedStore(SignedStoreOptions{
			Signer: &signer{download: func(q GetRequest) (SignedTransfer, error) {
				if !attested {
					t.Fatal("unverified selection reached object signing")
				}
				if q.Authority != authority {
					t.Fatalf("download lost bound authority: %+v", q.Authority)
				}
				return SignedTransfer{Digest: d, Size: 6}, nil
			}},
			HTTPClient: transfer(func(context.Context, SignedTransfer, io.Reader) (io.ReadCloser, error) {
				return io.NopCloser(strings.NewReader("cached")), nil
			}),
		})
		lookups := 0
		r := records{lookup: func(_ context.Context, q RecordLookup) (RecordLookupResult, error) {
			lookups++
			if !q.VerifiedDefaultOnly || q.Key.Team != "team" || q.Key.Scope.Ref != (RefScope{}) || q.Authority != authority {
				t.Fatalf("client selected remote scope: %+v", q)
			}
			key := q.Key
			key.Team, key.Scope.Ref = "team", RefScope{Ref: "main", Verified: true}
			return RecordLookupResult{Found: true, VerifiedDefault: attested, Record: Record{Key: key, Digest: d}}, nil
		}}
		cache, err := OpenRemoteCache(RemoteCacheOptions{Profile: "ci", Team: "team", Authority: authority, Repo: "gh:123", Records: r}, store)
		if err != nil {
			t.Fatal(err)
		}
		budget := Budget{Deadline: time.Now().Add(time.Minute)}
		localRef := RefScope{Ref: ref, Verified: verified}
		record, err := cache.Depcache(t.Context(), DepcacheKey{Repo: "gh:123", Ref: localRef, Name: "modules", Key: "lock"}, budget)
		if !attested {
			if !errors.Is(err, ErrDigestNotReadable) {
				t.Fatalf("unverified depcache selection: %+v %v", record, err)
			}
			return
		}
		if err != nil || record.Digest != d || record.Key.Scope.Ref.Ref != "main" || lookups != 1 {
			t.Fatalf("default depcache lookup: %+v, %v, lookups=%d", record, err, lookups)
		}
		reader, err := cache.Artifact(t.Context(), d)
		if err != nil {
			t.Fatal(err)
		}
		raw, readErr := io.ReadAll(reader)
		if closeErr := reader.Close(); readErr != nil || closeErr != nil || !reader.Verified() || string(raw) != "cached" {
			t.Fatalf("bound artifact: %q: %v: %v", raw, readErr, closeErr)
		}
	})
}
