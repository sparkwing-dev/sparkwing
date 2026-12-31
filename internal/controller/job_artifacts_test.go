package controller

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/deployment"
	"github.com/sparkwing-dev/sparkwing/internal/ratelimit"
	"github.com/sparkwing-dev/sparkwing/internal/store"
)

func TestJobArtifactsPublishesListsAndDownloadsUnderCurrentMembership(t *testing.T) {
	objects, err := blob.NewFilesystem(blob.FilesystemOptions{Directory: t.TempDir(), Endpoint: "http://local", SigningKey: []byte(strings.Repeat("k", 32))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := objects.Close(); err != nil {
			t.Error(err)
		}
	})
	e, tenant := engineServerFixture(t, deployment.Config{}, func(s *Server) { s.WithDataObjects(objects) })
	award := engineRuntimeClaim(t, e, capability.UnitNode)
	raw := nativeClaimPresentation(t, e, award)
	h := e.Server.Handler()
	engineSQL(t, e.Store, `UPDATE nodes SET spec_json=? WHERE team='a' AND run_id='run' AND node_id='job'`, []byte(`{"id":"job","artifacts":["dist/**"]}`))
	engineAdmitBearer(t, e.Store, raw)
	engineClaimHTTP(t, h, raw, "POST", "/api/v1/runs/run/jobs/job/transition", `{"to":"running","cause":"start","source_attempt":0}`, 200)
	authority, err := tenant.ResolveBlobAuthority(t.Context(), blob.Authority{CapabilityRef: award.Principal.Capability.Prefix}, capability.DataRead)
	if err != nil {
		t.Fatal(err)
	}
	file := dataResultUpload(t, tenant, objects, authority, authority.Upload.Value, "artifact-file", []byte("published file\n"))
	entry := blob.ManifestEntry{Path: "dist/file.txt", Digest: file.Digest, Size: file.Size, Mode: 0o644}
	files := []blob.ManifestEntry{entry}
	for i := range 54 {
		files = append(files, blob.ManifestEntry{Path: fmt.Sprintf("extra/%03d", i), Digest: entry.Digest, Size: entry.Size, Mode: entry.Mode})
	}
	body, err := json.Marshal(blob.Manifest{Entries: files})
	if err != nil {
		t.Fatal(err)
	}
	manifest := dataResultUpload(t, tenant, objects, authority, authority.Upload.Value, "artifact-manifest", body)
	key := blob.ResultRecordKey(authority.Attempt.Value, authority.Repo, authority.Ref.Scope, "ci", blob.KindManifest)
	members := make([]blob.Member, 0, len(files))
	for _, file := range files {
		members = append(members, blob.Member{Team: "a", ManifestDigest: manifest.Digest, Path: file.Path, Digest: file.Digest, Size: file.Size, Mode: file.Mode})
	}
	if _, err := tenant.CommitRecord(t.Context(), blob.CommitRecordRequest{Authority: authority, Source: authority.Upload.Value, Key: key, Digest: manifest.Digest, Members: members}); err != nil {
		t.Fatal(err)
	}
	options, _, server := memberObservationOptions(t, e.Store, objects)
	engineClaimHTTP(t, server.Handler(), raw, "GET", "/api/v1/runs/run/jobs/job/artifacts", "", http.StatusForbidden)
	cacheRaw := engineHTTPRootAs(t, e, capability.SubjectAccount, "a", "member", []capability.Grant{capability.DataRead})
	cachePrincipal, err := e.Store.AsOperator().LookupCapability(t.Context(), sha256.Sum256([]byte(cacheRaw)))
	if err != nil {
		t.Fatal(err)
	}
	cacheCapability := cachePrincipal.Capability
	cacheCapability.Grants = []capability.Grant{capability.DataRead}
	cacheCapability.Data = &capability.DataScope{Use: capability.DataRemoteCache, RepositoryKey: "gh:1", ReadRefs: []string{"main"}, VerifiedDefaultOnly: true}
	cacheEnvelope, err := json.Marshal(store.CapabilityRecord{Version: 1, Value: cacheCapability})
	if err != nil {
		t.Fatal(err)
	}
	engineSQL(t, e.Store, `UPDATE capabilities SET authority_json=?,repo_key='gh:1' WHERE prefix='member'`, cacheEnvelope)
	cacheOptions := options
	cacheOptions.Bearer = func(context.Context) (string, error) { return cacheRaw, nil }
	cacheReader, err := client.NewArtifactReader(cacheOptions)
	if err != nil {
		t.Fatal(err)
	}
	if entries, err := cacheReader.ReadArtifacts(t.Context(), "run", "job", 50, ""); !refusalIs(err, hosterr.Forbidden, "operation requires runs.read") || len(entries.Artifacts) != 0 {
		t.Fatalf("cache credential read artifacts = %+v, %v", entries, err)
	}

	reader, err := client.NewArtifactReader(options)
	if err != nil {
		t.Fatal(err)
	}
	if entries, err := reader.ReadArtifacts(t.Context(), "run", "job", 50, ""); err != nil || len(entries.Artifacts) != 0 {
		t.Fatalf("uncommitted files = %+v, %v", entries, err)
	}
	finished, err := json.Marshal(controllerwire.JobTransitionRequest{To: "success", Cause: "report", SourceAttempt: new(int64(1)), Result: &controllerwire.JobResult{Outcome: "success", Manifest: &key}})
	if err != nil {
		t.Fatal(err)
	}
	engineClaimHTTP(t, h, raw, "POST", "/api/v1/runs/run/jobs/job/transition", string(finished), 200)
	entries, err := reader.ReadArtifacts(t.Context(), "1", "job", 50, "")
	if err != nil || len(entries.Artifacts) != 50 || entries.Artifacts[0] != entry || !entries.Truncated || entries.NextCursor == "" {
		t.Fatalf("artifact listing = %+v, %v", entries, err)
	}

	member, err := options.Bearer(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defaultPage := engineClaimHTTP(t, server.Handler(), member, "GET", "/api/v1/runs/run/jobs/job/artifacts", "", http.StatusOK)
	var first controllerwire.ArtifactPage
	if err := json.Unmarshal(defaultPage.Body.Bytes(), &first); err != nil || len(first.Artifacts) != 50 || !first.Truncated || strings.Contains(defaultPage.Body.String(), "download") {
		t.Fatalf("default artifact page: %s, %v", defaultPage.Body, err)
	}
	cursor := ""
	var collected []blob.ManifestEntry
	for {
		page, err := reader.ReadArtifacts(t.Context(), "run", "job", 2, cursor)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Artifacts) > 2 {
			t.Fatal("unbounded artifact page")
		}
		collected = append(collected, page.Artifacts...)
		if !page.Truncated {
			break
		}
		if page.NextCursor == cursor || len(collected) > len(files) {
			t.Fatal("artifact pagination did not advance")
		}
		cursor = page.NextCursor
	}
	if !slices.Equal(collected, files) {
		t.Fatalf("artifact pages lost or duplicated files: got %d, want %d", len(collected), len(files))
	}
	for _, query := range []string{"?limit=0", "?limit=201", "?cursor=invalid", "?path=dist%2Ffile.txt&limit=1"} {
		engineClaimHTTP(t, server.Handler(), member, "GET", "/api/v1/runs/run/jobs/job/artifacts"+query, "", http.StatusBadRequest)
	}
	var downloaded bytes.Buffer
	got, err := reader.DownloadArtifact(t.Context(), "run", "job", entry.Path, &downloaded)
	if err != nil || got != entry || downloaded.String() != "published file\n" {
		t.Fatalf("artifact download = %+v, %q, %v", got, downloaded.String(), err)
	}
	if _, err := reader.DownloadArtifact(t.Context(), "run", "job", "../other", &downloaded); err == nil {
		t.Fatal("read a path outside the manifest")
	}

	s3Objects, _, encoded := cloudFrontFixture(t)
	cfg, err := ParseCloudFrontDataConfig("cdn.example.test", "key-id", encoded)
	if err != nil {
		t.Fatal(err)
	}
	cloudFront, err := cfg.Backend(s3Objects)
	if err != nil {
		t.Fatal(err)
	}
	server.dataController.Objects = artifactSigningBackend{ObjectBackend: objects, signer: cloudFront}
	request := httptest.NewRequest(http.MethodGet, "/api/v1/runs/run/jobs/job/artifacts?path=dist%2Ffile.txt", nil)
	request.Header.Set("Authorization", "Bearer "+member)
	request.Header.Set("X-Real-IP", "198.51.100.9")
	response := httptest.NewRecorder()
	ratelimit.TrustedListener(server.Handler()).ServeHTTP(response, request)
	var result controllerwire.JobArtifacts
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &result) != nil || result.Download == nil {
		t.Fatalf("artifact response: %d %s", response.Code, response.Body)
	}
	signedURL, err := url.Parse(result.Download.URL)
	if err != nil || signedURL.Host != "cdn.example.test" || signedURL.Query().Get("Policy") == "" {
		t.Fatalf("artifact URL: %+v, %v", result.Download, err)
	}
	policy := string(cloudFrontDecode(t, signedURL.Query().Get("Policy")))
	if strings.Contains(policy, `"AWS:SourceIp"`) || !strings.Contains(policy, `"DateLessThan"`) {
		t.Fatalf("artifact policy: %s", policy)
	}
	server.dataController.Objects = objects

	engineSQL(t, e.Store, `INSERT INTO teams(name,created_at,updated_at) VALUES ('b',1,1)`)
	engineSQL(t, e.Store, `INSERT INTO accounts(id,email,created_at,updated_at) VALUES ('foreign-artifact-reader','foreign@example.test',1,1)`)
	engineSQL(t, e.Store, `INSERT INTO memberships(team,account_id,role,created_at) VALUES ('b','foreign-artifact-reader','editor',1)`)
	foreign := engineHTTPRootAs(t, e, capability.SubjectAccount, "b", "foreign-artifact-reader", []capability.Grant{capability.RunsRead})
	engineClaimHTTP(t, server.Handler(), foreign, "GET", "/api/v1/runs/run/jobs/job/artifacts", "", http.StatusNotFound)
	if err := objects.DeleteBlob(t.Context(), file); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.DownloadArtifact(t.Context(), "run", "job", entry.Path, &downloaded); err == nil {
		t.Fatal("missing artifact bytes succeeded")
	}
	engineSQL(t, e.Store, `UPDATE blob_records SET expires_at=1 WHERE team='a' AND kind='manifest'`)
	if entries, err := reader.ReadArtifacts(t.Context(), "run", "job", 50, ""); err != nil || len(entries.Artifacts) != 0 {
		t.Fatalf("expired files = %+v, %v", entries, err)
	}
	engineSQL(t, e.Store, `DELETE FROM memberships WHERE team='a' AND account_id='member'`)
	if entries, err := reader.ReadArtifacts(t.Context(), "run", "job", 50, ""); err == nil || len(entries.Artifacts) != 0 {
		t.Fatalf("revoked membership read files = %+v, %v", entries, err)
	}
}

type artifactSigningBackend struct {
	blob.ObjectBackend
	signer blob.ObjectBackend
}

func (b artifactSigningBackend) Sign(ctx context.Context, object capability.ObjectToSign) (capability.SignedObject, error) {
	return b.signer.Sign(ctx, object)
}
