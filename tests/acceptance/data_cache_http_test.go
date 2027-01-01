package acceptance_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/quick"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controller"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

type cacheHTTPTransactions struct {
	*dataTransactions
	depHit blob.DepcacheHit
}

func (f *cacheHTTPTransactions) LookupDepcache(ctx context.Context, r blob.DepcacheLookup) (blob.DepcacheHit, error) {
	_, err := f.dataTransactions.LookupDepcache(ctx, r)
	return f.depHit, err
}

func newCacheHTTPFixture(t testing.TB) (*dataHTTPFixture, *cacheHTTPTransactions) {
	t.Helper()
	f := newDataHTTPFixture()
	tenant, err := f.data.ResolveTenant(t.Context(), "team")
	if err != nil {
		t.Fatal(err)
	}
	tx := &cacheHTTPTransactions{dataTransactions: tenant.(*dataTransactions)}
	f.data.ResolveTenant = func(_ context.Context, team store.Team) (controller.TenantHandle, error) {
		if team != "team" {
			t.Fatalf("foreign tenant %s", team)
		}
		return tx, nil
	}
	return f, tx
}

func TestDataRecordClientVerifiedDefaultSelection(t *testing.T) {
	f, tx := newCacheHTTPFixture(t)
	f.boundary = authorityMember()
	p := &f.boundary.snapshot.Authorities[0].Principal
	p.Capability.Grants = []capability.Grant{capability.DataRead}
	p.Capability.Data = &capability.DataScope{Use: capability.DataRemoteCache, RepositoryKey: "gh:12", ReadRefs: []string{"main"}, VerifiedDefaultOnly: true}
	authority := blob.Authority{CapabilityRef: p.Authority.ID, Principal: blob.Principal(p.Capability.Subject.ID), Repo: "gh:12"}
	f.data.ResolveAuthority = func(context.Context, capability.Authorized) (blob.Authority, error) { return authority, nil }
	const body = "cache contents"
	digest := blob.Digest(fmt.Sprintf("%x", sha256.Sum256([]byte(body))))
	key := blob.RecordKey{Team: "team", Kind: blob.KindDepcache, Name: "modules", Scope: blob.Scope{Repo: "gh:12", Key: string(digest)}}
	selected := key
	selected.Scope.Ref = blob.RefScope{Ref: "main", Verified: true}
	tx.lookupResult = blob.RecordLookupResult{Found: true, Record: blob.Record{
		Key: selected, Digest: digest, Uploader: "private-uploader", Source: blob.UploadIdentity{CapabilityRef: "private-capability"},
		RefFacts: blob.RefFacts{Scope: selected.Scope.Ref, DefaultBranch: "main", DefaultBranchVerified: true, AppDeliveryKey: "private-delivery", SHA: "private-sha"},
	}}
	h := f.handler()
	f.data.ReadBlob = func(_ context.Context, a blob.Authority, d blob.Digest) (blob.Blob, error) {
		if a != authority || d != digest {
			t.Fatalf("foreign download: %+v %s", a, d)
		}
		return blob.Blob{Team: "team", Digest: d, Size: int64(len(body))}, nil
	}
	transport := surfaceTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "objects.example" {
			if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
				t.Fatal("profile credential reached object storage")
			}
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if strings.Contains(w.Body.String(), "private-") {
			t.Fatalf("private record authority escaped: %s", w.Body.String())
		}
		return w.Result(), nil
	})
	signer, records, err := client.NewDataClient(client.EngineOptions{URL: "https://controller.test", Bearer: func(context.Context) (string, error) { return f.boundary.raw, nil }, HTTP: &http.Client{Transport: transport}})
	if err != nil {
		t.Fatal(err)
	}
	result, err := records.LookupRecord(t.Context(), blob.RecordLookup{Key: key, VerifiedDefaultOnly: true})
	if err != nil || !result.Found || result.Record.Key != selected || result.Record.Digest != digest || !tx.lookup.VerifiedDefaultOnly || tx.lookup.Authority != authority {
		t.Fatalf("verified-default HTTP record: %+v %v lookup=%+v", result, err, tx.lookup)
	}
	if !result.VerifiedDefault || result.Record.RefFacts != (blob.RefFacts{}) || len(result.ReadSet.Edges) != 0 {
		t.Fatalf("selection manufactured private source proof: %+v", result)
	}
	bytes := blob.NewSignedStore(blob.SignedStoreOptions{Signer: signer, HTTPClient: blob.TransferClient{Transport: transport}})
	cache, err := blob.OpenRemoteCache(blob.RemoteCacheOptions{Profile: "ci", Team: "team", Repo: authority.Repo, Authority: authority, Records: records}, bytes)
	if err != nil {
		t.Fatal(err)
	}
	record, err := cache.Depcache(t.Context(), blob.DepcacheKey{Repo: authority.Repo, Name: "modules", Key: string(digest)}, blob.Budget{Deadline: time.Now().Add(time.Minute)})
	if err != nil || record.Digest != digest {
		t.Fatalf("remote cache over private HTTP projection: %+v %v", record, err)
	}
	r, err := cache.Artifact(t.Context(), digest)
	if err != nil {
		t.Fatal(err)
	}
	got, readErr := io.ReadAll(r)
	if err := r.Close(); readErr != nil || err != nil || !r.Verified() || string(got) != body {
		t.Fatalf("verified artifact: %q %v %v", got, readErr, err)
	}
	p.Capability.RevokedAt = &f.boundary.snapshot.Now
	if r, err := cache.Artifact(t.Context(), digest); err == nil {
		_ = r.Close()
		t.Fatal("prior verified selection bypassed credential revocation")
	}
}

const cacheBody = `{"name":"go","key":"sum","deadline":"2100-01-01T00:00:00Z"}`

func TestDataCacheHTTPUsesBoundScope(t *testing.T) {
	for _, operation := range []string{"depcache/lookup"} {
		t.Run(operation, func(t *testing.T) {
			f, tx := newCacheHTTPFixture(t)
			tx.depHit = blob.DepcacheHit{Found: true, Record: blob.Record{Digest: dataDigest()}, Source: blob.RestoreDefaultBranch}
			w := authorityHTTP(f.handler(), f.boundary, "POST", "/api/v1/data/"+operation+"?team=foreign&ref=main", cacheBody)
			var result struct{ Found bool }
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || !result.Found || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("HTTP %d %s", w.Code, w.Body.String())
			}
			want := dataAuthority(dataAuthorized())
			want.CapabilityRef = f.boundary.snapshot.Authorities[0].Principal.Authority.ID
			want.Principal = "runner"
			want.Upload.Value.CapabilityRef, want.Upload.Value.Principal = want.CapabilityRef, want.Principal
			var authority blob.Authority
			var repo runspec.RepoKey
			var ref blob.RefScope
			var deadline time.Time
			switch operation {
			case "depcache/lookup":
				authority, repo, ref, deadline = tx.depcache.Authority, tx.depcache.Key.Repo, tx.depcache.Key.Ref, tx.depcache.Budget.Deadline
				if tx.depcache.Key.Name != "go" || tx.depcache.Key.Key != "sum" {
					t.Fatalf("depcache=%+v", tx.depcache)
				}
			}
			if authority != want || repo != want.Repo || ref != want.Ref.Scope || deadline.Year() != 2100 {
				t.Fatalf("authority=%+v repo=%s ref=%+v deadline=%v", authority, repo, ref, deadline)
			}
		})
	}
}

func TestDataCacheHTTPPrivateFactsNeverLeaveResponse(t *testing.T) {
	property := func(value string, operationIndex uint8) bool {
		f, tx := newCacheHTTPFixture(t)
		secret := "private:" + value
		tx.depHit = blob.DepcacheHit{Found: true, Source: blob.RestoreDefaultBranch, Record: blob.Record{Digest: dataDigest(), Uploader: blob.Principal(secret), Source: blob.UploadIdentity{CapabilityRef: secret, Principal: blob.Principal(secret), Team: secret, RunID: secret}, RefFacts: blob.RefFacts{SHA: secret, AppDeliveryKey: secret}}, ReadSet: blob.ReadSet{Reader: dataAuthority(dataAuthorized()).Attempt.Value, Edges: []blob.ReadEdge{{Source: runspec.AttemptIdentity{Team: secret, RunID: secret, NodeID: secret}}}}}
		operations := []string{"depcache/lookup"}
		operation := operations[int(operationIndex)%len(operations)]
		w := authorityHTTP(f.handler(), f.boundary, "POST", "/api/v1/data/"+operation, cacheBody)
		var result map[string]json.RawMessage
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || len(result) != 3 || strings.Contains(w.Body.String(), "private:") {
			return false
		}
		var record map[string]json.RawMessage
		if json.Unmarshal(result["record"], &record) != nil || len(record) != 10 {
			return false
		}
		allowed := []string{"kind", "repo", "ref", "pipeline", "job", "key", "name", "digest", "provenance", "created_at"}
		for key := range record {
			if !slices.Contains(allowed, key) {
				return false
			}
		}
		return string(result["found"]) == "true" && string(result["source"]) == `"default_branch"` && string(record["digest"]) == `"`+string(dataDigest())+`"`
	}
	if err := quick.Check(property, &quick.Config{MaxCount: 64}); err != nil {
		t.Fatal(err)
	}
	for _, operation := range []string{"depcache/lookup"} {
		f, tx := newCacheHTTPFixture(t)
		tx.depHit.Record.Uploader = "private-uploader"
		w := authorityHTTP(f.handler(), f.boundary, "POST", "/api/v1/data/"+operation, cacheBody)
		if w.Code != 200 || strings.Contains(w.Body.String(), "private") || !strings.Contains(w.Body.String(), `"found":false`) {
			t.Fatalf("miss HTTP %d %s", w.Code, w.Body.String())
		}
	}
}

func TestDataCacheHTTPRepoReaderKeepsTrustedFallback(t *testing.T) {
	for _, session := range []bool{false, true} {
		f, tx := newCacheHTTPFixture(t)
		f.boundary = authorityMember()
		p := &f.boundary.snapshot.Authorities[0].Principal
		p.Capability.Grants = []capability.Grant{capability.DataRead}
		p.Capability.Data = &capability.DataScope{Use: capability.DataRemoteCache, RepositoryKey: "gh:12", ReadRefs: []string{"main"}, VerifiedDefaultOnly: true}
		if session {
			p.Class, p.Authority = capability.CredentialSession, sessionReference(*p)
		}
		authority := blob.Authority{CapabilityRef: p.Authority.ID, Principal: blob.Principal(p.Capability.Subject.ID), Repo: "gh:12"}
		f.data.ResolveAuthority = func(context.Context, capability.Authorized) (blob.Authority, error) { return authority, nil }
		h := f.handler()
		for _, operation := range []string{"depcache/lookup"} {
			w := authorityHTTP(h, f.boundary, "POST", "/api/v1/data/"+operation, cacheBody)
			if w.Code != 200 {
				t.Fatalf("HTTP %d %s", w.Code, w.Body.String())
			}
		}
		if tx.depcache.Authority != authority || tx.depcache.Key.Ref != (blob.RefScope{}) {
			t.Fatalf("depcache=%+v", tx.depcache)
		}
	}
}

func TestDataCacheHTTPRefusesDeadOrInsufficientAuthority(t *testing.T) {
	for _, operation := range []string{"depcache/lookup"} {
		for _, state := range []string{"missing", "revoked", "cancelled", "no read", "no write", "edge", "resolver", "transaction", "missing controller"} {
			t.Run(operation+"/"+state, func(t *testing.T) {
				f, tx := newCacheHTTPFixture(t)
				p := &f.boundary.snapshot.Authorities[0].Principal
				status, code := 401, hosterr.Unauthenticated
				switch state {
				case "missing":
					f.boundary.raw = ""
				case "revoked":
					p.Capability.RevokedAt = &f.boundary.snapshot.Now
				case "cancelled":
					f.boundary.snapshot.Binding.RunCancelled = true
					status, code = 403, hosterr.Forbidden
				case "no read", "no write":
					grant := capability.DataRead
					if state == "no write" {
						grant = capability.DataWrite
					}
					p.Capability.Grants = slices.DeleteFunc(p.Capability.Grants, func(g capability.Grant) bool { return g == grant })
					status, code = 403, hosterr.Forbidden
					if state == "no write" {
						status = 200
					}
				case "edge":
					f.edges.err = blob.ErrDigestNotReadable
					status, code = 403, hosterr.Forbidden
				case "resolver":
					f.data.ResolveAuthority = func(context.Context, capability.Authorized) (blob.Authority, error) {
						return blob.Authority{}, errors.New("private origin failure")
					}
					status, code = 500, hosterr.Internal
				case "transaction":
					tx.lookupErr, tx.settleErr = errors.New("private transaction failure"), errors.New("private transaction failure")
					status, code = 500, hosterr.Internal
				case "missing controller":
					f.data = nil
					status, code = 500, hosterr.PolicyMissing
				}
				w := authorityHTTP(f.handler(), f.boundary, "POST", "/api/v1/data/"+operation, cacheBody)
				if status == 200 {
					if w.Code != status {
						t.Fatalf("HTTP %d %s", w.Code, w.Body.String())
					}
					return
				}
				assertEngineError(t, w, status, code)
				if strings.Contains(w.Body.String(), "private") || state != "transaction" && len(*f.events) > 1 {
					t.Fatalf("body=%s events=%v", w.Body.String(), *f.events)
				}
			})
		}
	}
}

func TestDataCacheHTTPRejectsCallerAuthority(t *testing.T) {
	property := func(value string, index uint8) bool {
		fields := []string{"authority", "repo", "ref", "verified", "default_branch", "destination", "run_id", "generation", "read_set", "provenance", "upload"}
		for _, operation := range []string{"depcache/lookup"} {
			f, _ := newCacheHTTPFixture(t)
			var body map[string]any
			if err := json.Unmarshal([]byte(cacheBody), &body); err != nil {
				t.Fatal(err)
			}
			body[fields[int(index)%len(fields)]] = value
			encoded, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			w := authorityHTTP(f.handler(), f.boundary, "POST", "/api/v1/data/"+operation, string(encoded))
			if w.Code != 400 || len(*f.events) != 0 {
				return false
			}
		}
		return true
	}
	for i := range uint8(11) {
		if !property("forged", i) {
			t.Fatalf("accepted field %d", i)
		}
	}
	if err := quick.Check(property, &quick.Config{MaxCount: 64}); err != nil {
		t.Fatal(err)
	}
	for _, operation := range []string{"depcache/lookup"} {
		for _, body := range []string{"null", "{}", "[]", `{} {}`, `{"name":"go","key":"sum","key":"other"}`, `{"name":"go","key":"sum","deadline":null}`} {
			f, _ := newCacheHTTPFixture(t)
			w := authorityHTTP(f.handler(), f.boundary, "POST", "/api/v1/data/"+operation, body)
			assertEngineError(t, w, 400, apierr.BadRequest)
			if len(*f.events) != 0 {
				t.Fatal("invalid body reached records")
			}
		}
		for _, method := range []string{"GET", "HEAD", "PUT", "DELETE"} {
			f, _ := newCacheHTTPFixture(t)
			w := authorityHTTP(f.handler(), f.boundary, method, "/api/v1/data/"+operation, "")
			assertEngineError(t, w, 405, hosterr.MethodNotAllowed)
		}
	}
}
