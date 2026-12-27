package controller

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/quick"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/storage/logseg"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

func TestCompletedTriggerLogRouteSealsQuietStream(t *testing.T) {
	e, _ := engineRuntimeStore(t)
	objects, err := blob.NewFilesystem(blob.FilesystemOptions{Directory: t.TempDir(), Endpoint: "http://local", SigningKey: bytes.Repeat([]byte{41}, 32)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := objects.Close(); err != nil {
			t.Error(err)
		}
	})
	engineHTTPRoot(t, e, "a", "runner", []capability.Grant{capability.TriggersClaim})
	claim, err := e.Store.AsOperator().ClaimUnit(t.Context(), store.UnitDemand{CapabilityPrefix: "runner", Target: &store.UnitRef{Kind: capability.UnitTrigger, RunID: "run"}})
	if err != nil {
		t.Fatal(err)
	}
	principal, err := e.Store.AsOperator().LookupCapability(t.Context(), sha256.Sum256(claim.Bearer))
	if err != nil {
		t.Fatal(err)
	}
	owner := capability.Authorized{Principal: principal, Binding: principal.Capability.Binding, Target: capability.Target{Team: "a", RunID: "run"}}
	if _, err := e.Finish(t.Context(), owner, controllerwire.FinishRequest{}); err != nil {
		t.Fatal(err)
	}
	subject := blob.LogSubject{Kind: blob.LogOwnerUnit, Team: "a", RunID: "run", Unit: &blob.LogUnit{Kind: blob.LogTrigger, Generation: int64(claim.Award.Generation)}}
	body, err := json.Marshal(logCommitRequest{Subject: subject, Final: true})
	if err != nil {
		t.Fatal(err)
	}
	h := e.Server.Handler()
	engineClaimHTTP(t, h, string(claim.Bearer), "POST", "/api/v1/claims/"+url.PathEscape(principal.Capability.UnitID)+"/log-manifest", string(body), http.StatusOK)
	options, _, _ := memberObservationOptions(t, e.Store, objects)
	reader, err := client.NewLogReader(options)
	if err != nil {
		t.Fatal(err)
	}
	page, err := reader.ReadLogs(t.Context(), "run", controllerwire.LogQuery{})
	if err != nil || !page.Complete {
		t.Fatalf("quiet log follow did not complete: %+v %v", page, err)
	}
}

func TestLogSubmissionRoutesCommitOnlyTheirExactAuthorizedSubject(t *testing.T) {
	e, _, raw := engineClaimHTTPFixture(t, []capability.Grant{capability.NodesClaim})
	objects, err := blob.NewFilesystem(blob.FilesystemOptions{
		Directory: t.TempDir(), Endpoint: "https://controller.invalid", SigningKey: bytes.Repeat([]byte{41}, 32),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := objects.Close(); err != nil {
			t.Error(err)
		}
	})
	server := New(e.Store, nil).WithEngineController(e.EngineController).WithDataController(NewDataController(e.Store, DataController{Objects: objects}))
	h := server.Handler()
	response := engineClaimHTTP(t, h, raw, "POST", "/api/v1/runners/claim", `{"runner_version":"v1","kinds":["node"]}`, 200)
	var award controllerwire.ClaimResponse
	if err := json.Unmarshal(response.Body.Bytes(), &award); err != nil || award.Claim == nil {
		t.Fatalf("claim: %v", err)
	}
	claim := award.Claim
	engineAdmitBearer(t, e.Store, claim.Capability)
	engineClaimHTTP(t, h, claim.Capability, "POST", "/api/v1/runs/run/jobs/job/transition", `{"to":"running","cause":"start","source_attempt":0}`, 200)
	subject := blob.LogSubject{Kind: blob.LogJobAttempt, Team: "a", RunID: "run", Attempt: &runspec.AttemptIdentity{Team: "a", RunID: "run", NodeID: "job", Attempt: 1, Generation: claim.Binding.Generation}}
	plain := []byte("masked log\n")
	var compressed bytes.Buffer
	z := gzip.NewWriter(&compressed)
	if _, err := z.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(compressed.Bytes())
	first := runstate.Segment{Index: 1, Size: int64(len(plain)), StoredBytes: int64(compressed.Len()), Digest: hex.EncodeToString(digest[:])}
	second := runstate.Segment{Index: 2, Offset: int64(len(plain)), Size: int64(len(plain)), StoredBytes: int64(compressed.Len()), Digest: first.Digest}
	sign := func(index, size int64, status int) blob.LogUploadURL {
		encoded, err := json.Marshal(blob.LogSigningRequest{Subject: subject, Index: index, Size: size, Digest: blob.Digest(first.Digest)})
		if err != nil {
			t.Fatal(err)
		}
		response := engineClaimHTTP(t, h, claim.Capability, "POST", "/api/v1/runs/run/jobs/job/log-segments", string(encoded), status)
		var slot blob.LogUploadURL
		if status == 200 {
			if err := json.Unmarshal(response.Body.Bytes(), &slot); err != nil || slot.RetentionClass != "r30" || slot.Index != index || slot.URL == "" {
				t.Fatalf("slot=%+v: %v", slot, err)
			}
		}
		return slot
	}
	sign(1, 0, 400)
	sign(1, limits.LogSegmentUploadBytes+1, 400)
	sign(0, limits.LogManifestBytes+1, 400)
	put := func(slot blob.LogUploadURL, body []byte) int {
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPut, slot.URL, bytes.NewReader(body))
		for key, value := range slot.Headers {
			request.Header.Set(key, value)
		}
		h.ServeHTTP(response, request)
		return response.Code
	}
	for _, index := range []int64{1, 2} {
		slot := sign(index, int64(compressed.Len()), 200)
		if code := put(slot, append(bytes.Clone(compressed.Bytes()), 0)); code != http.StatusBadRequest {
			t.Fatalf("log PUT with unsigned length = %d", code)
		}
		if code := put(slot, compressed.Bytes()); code != http.StatusCreated {
			t.Fatalf("log PUT = %d", code)
		}
	}
	for _, segment := range []runstate.Segment{first, second} {
		encoded, err := json.Marshal(logCommitRequest{Subject: subject, Segments: []runstate.Segment{segment}})
		if err != nil {
			t.Fatal(err)
		}
		engineClaimHTTP(t, h, claim.Capability, "POST", "/api/v1/runs/run/jobs/job/log-manifest", string(encoded), 200)
	}
	// The final commit verifies the stored manifest, since a create-only refusal on its PUT proves nothing about it.
	manifest := []byte(`{"status":"complete"}`)
	manifestSum := sha256.Sum256(manifest)
	signManifest, err := json.Marshal(blob.LogSigningRequest{Subject: subject, Index: 0, Size: int64(len(manifest)), Digest: blob.Digest(hex.EncodeToString(manifestSum[:]))})
	if err != nil {
		t.Fatal(err)
	}
	var manifestSlot blob.LogUploadURL
	if err := json.Unmarshal(engineClaimHTTP(t, h, claim.Capability, "POST", "/api/v1/runs/run/jobs/job/log-segments", string(signManifest), 200).Body.Bytes(), &manifestSlot); err != nil {
		t.Fatal(err)
	}
	if code := put(manifestSlot, manifest); code != http.StatusCreated {
		t.Fatalf("manifest PUT = %d", code)
	}
	otherSum := sha256.Sum256([]byte("other"))
	commit := logCommitRequest{
		Subject: subject, Segments: []runstate.Segment{first, second}, Final: true,
		Manifest: &blob.LogUploadCheck{Subject: subject, Size: int64(len(manifest)), Digest: blob.Digest(hex.EncodeToString(otherSum[:]))},
	}
	encoded, err := json.Marshal(commit)
	if err != nil {
		t.Fatal(err)
	}
	engineClaimHTTP(t, h, claim.Capability, "POST", "/api/v1/runs/run/jobs/job/log-manifest", string(encoded), http.StatusUnprocessableEntity)
	commit.Manifest.Digest = blob.Digest(hex.EncodeToString(manifestSum[:]))
	if encoded, err = json.Marshal(commit); err != nil {
		t.Fatal(err)
	}
	engineClaimHTTP(t, h, claim.Capability, "POST", "/api/v1/runs/run/jobs/job/log-manifest", string(encoded), 200)
	engineClaimHTTP(t, h, claim.Capability, "POST", "/api/v1/runs/run/jobs/job/log-manifest", string(encoded), 200)
	tenant, err := e.Store.ForTeam(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}
	principal, err := e.Store.AsOperator().LookupCapability(t.Context(), sha256.Sum256([]byte(claim.Capability)))
	if err != nil {
		t.Fatal(err)
	}
	a := capability.Authorized{Principal: principal, Binding: claim.Binding, Target: capability.Target{Team: "a", RunID: "run", NodeID: "job"}}
	view, err := tenant.ReadLogSegments(t.Context(), engineActor(a), blob.LogReadRequest{Subject: subject})
	if err != nil || !view.Complete || len(view.Segments) != 2 {
		t.Fatalf("view=%+v: %v", view, err)
	}
	history := engineClaimHTTP(t, h, claim.Capability, "GET", "/api/v1/runs/run/jobs/job/attempts", "", 200)
	if strings.Contains(history.Body.String(), "holder") || strings.Contains(history.Body.String(), "capability") || !strings.Contains(history.Body.String(), `"attempt":1`) {
		t.Fatalf("private or missing attempt projection: %s", history.Body.String())
	}
	var output bytes.Buffer
	read, err := (logseg.CommittedReader{Records: tenant, Objects: objects}).Read(t.Context(), engineActor(a), blob.LogReadRequest{Subject: subject}, &output)
	if err != nil || !read.Complete || !bytes.Equal(output.Bytes(), bytes.Repeat(plain, 2)) {
		t.Fatalf("committed bytes = %q, %+v: %v", output.Bytes(), read, err)
	}
	response = engineClaimHTTP(t, h, claim.Capability, "GET", "/api/v1/runs/run/jobs/job/logs", "", http.StatusOK)
	if !bytes.Equal(response.Body.Bytes(), output.Bytes()) {
		t.Fatalf("controller log read = %q; want %q", response.Body.Bytes(), output.Bytes())
	}
	signing := blob.LogSigningRequest{Subject: subject, Index: 1, Size: first.StoredBytes, Digest: blob.Digest(first.Digest)}
	property := func(choice uint8, noise string) bool {
		wrong := signing
		identity := *signing.Subject.Attempt
		wrong.Subject.Attempt = &identity
		switch choice % 4 {
		case 0:
			wrong.Subject.Team += noise + "x"
			identity.Team = wrong.Subject.Team
		case 1:
			wrong.Subject.RunID += noise + "x"
			identity.RunID = wrong.Subject.RunID
		case 2:
			identity.NodeID += noise + "x"
		case 3:
			identity.Generation++
		}
		encoded, err := json.Marshal(wrong)
		if err != nil {
			return false
		}
		response := engineClaimHTTP(t, h, claim.Capability, "POST", "/api/v1/runs/run/jobs/job/log-segments", string(encoded), http.StatusBadRequest)
		return !strings.Contains(response.Body.String(), "https://controller.invalid")
	}
	if err := quick.Check(property, &quick.Config{MaxCount: 30}); err != nil {
		t.Fatal(err)
	}
}

func TestAttemptLogsWithoutSegmentsDoNotNeedPhysicalBackend(t *testing.T) {
	e, _, raw := engineClaimHTTPFixture(t, []capability.Grant{capability.NodesClaim})
	server := New(e.Store, nil).WithEngineController(e.EngineController)
	h := server.Handler()
	response := engineClaimHTTP(t, h, raw, "POST", "/api/v1/runners/claim", `{"runner_version":"v1","kinds":["node"]}`, 200)
	var award controllerwire.ClaimResponse
	if err := json.Unmarshal(response.Body.Bytes(), &award); err != nil || award.Claim == nil {
		t.Fatalf("claim: %v", err)
	}
	claim := award.Claim
	engineAdmitBearer(t, e.Store, claim.Capability)
	engineClaimHTTP(t, h, claim.Capability, "POST", "/api/v1/runs/run/jobs/job/transition", `{"to":"running","cause":"start","source_attempt":0}`, 200)
	subject := blob.LogSubject{Kind: blob.LogJobAttempt, Team: "a", RunID: "run", Attempt: &runspec.AttemptIdentity{Team: "a", RunID: "run", NodeID: "job", Attempt: 1, Generation: claim.Binding.Generation}}
	view, err := teststore.ForTeam(t, e.Store, "a").ReadRunView(t.Context(), "run")
	if err != nil || !slices.ContainsFunc(view.Logs, func(got blob.LogSubject) bool { return reflect.DeepEqual(got, subject) }) {
		t.Fatalf("attempt start did not register its stream: %+v %v", view.Logs, err)
	}
	body, _ := json.Marshal(logCommitRequest{Subject: subject, Final: true})
	engineClaimHTTP(t, h, claim.Capability, "POST", "/api/v1/runs/run/jobs/job/log-manifest", string(body), 200)
}

// A log slot's bytes pass the storage rule before the controller signs anything, so a team at its storage limit
// gets a quota refusal and no URL to upload to.
func TestLogSigningRefusesATeamAtItsStorageLimit(t *testing.T) {
	e, _, raw := engineClaimHTTPFixture(t, []capability.Grant{capability.NodesClaim})
	objects, err := blob.NewFilesystem(blob.FilesystemOptions{
		Directory: t.TempDir(), Endpoint: "https://controller.invalid", SigningKey: bytes.Repeat([]byte{41}, 32),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := objects.Close(); err != nil {
			t.Error(err)
		}
	})
	h := New(e.Store, nil).WithEngineController(e.EngineController).WithDataController(NewDataController(e.Store, DataController{Objects: objects})).Handler()
	response := engineClaimHTTP(t, h, raw, "POST", "/api/v1/runners/claim", `{"runner_version":"v1","kinds":["node"]}`, 200)
	var award controllerwire.ClaimResponse
	if err := json.Unmarshal(response.Body.Bytes(), &award); err != nil || award.Claim == nil {
		t.Fatalf("claim: %v", err)
	}
	claim := award.Claim
	engineAdmitBearer(t, e.Store, claim.Capability)
	engineClaimHTTP(t, h, claim.Capability, "POST", "/api/v1/runs/run/jobs/job/transition", `{"to":"running","cause":"start","source_attempt":0}`, 200)
	subject := blob.LogSubject{Kind: blob.LogJobAttempt, Team: "a", RunID: "run", Attempt: &runspec.AttemptIdentity{Team: "a", RunID: "run", NodeID: "job", Attempt: 1, Generation: claim.Binding.Generation}}
	sign := func(index, size int64, status int) *httptest.ResponseRecorder {
		encoded, err := json.Marshal(blob.LogSigningRequest{Subject: subject, Index: index, Size: size, Digest: blob.Digest(strings.Repeat("a", 64))})
		if err != nil {
			t.Fatal(err)
		}
		return engineClaimHTTP(t, h, claim.Capability, "POST", "/api/v1/runs/run/jobs/job/log-segments", string(encoded), status)
	}
	firstURL := sign(1, 3, http.StatusOK)
	tenant, err := e.Store.ForTeam(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}
	before, err := tenant.StorageRetainedBytes(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// A signed slot keeps its first size: asking again for more bytes stores no more.
	againURL := sign(1, 4, http.StatusOK)
	if after, err := tenant.StorageRetainedBytes(t.Context()); err != nil || after != before {
		t.Fatalf("re-signing a 3-byte slot for 4 bytes changed retained storage from %d to %d: %v", before, after, err)
	}
	// The URL's deadline is fixed at first signing; once it passes, no new URL exists for the uncommitted slot.
	var first, again blob.LogUploadURL
	if json.Unmarshal(firstURL.Body.Bytes(), &first) != nil || json.Unmarshal(againURL.Body.Bytes(), &again) != nil || first.ExpiresAt.IsZero() || !again.ExpiresAt.Equal(first.ExpiresAt) {
		t.Fatalf("re-signed deadline %v; want the first %v", again.ExpiresAt, first.ExpiresAt)
	}
	if _, err := teststore.SQL(t, e.Store).ExecContext(t.Context(), `UPDATE log_slots SET created_at=created_at-? WHERE team='a' AND n=1`, int64(limits.LogUploadURLTTL)); err != nil {
		t.Fatal(err)
	}
	sign(1, 3, http.StatusConflict)
	if _, err := e.Store.AsOperator().WriteStorageQuota(t.Context(), teststore.OperatorAuthorized(t, e.Store, "a"), store.StorageQuota{MaxBytesPerRun: 4}); err != nil {
		t.Fatal(err)
	}
	refused := sign(2, 1<<20, http.StatusTooManyRequests)
	if strings.Contains(refused.Body.String(), "url") {
		t.Fatalf("refused signing = %s; want no upload URL", refused.Body.String())
	}
	for _, want := range []string{"quota_exceeded", "bytes_per_run", "operator override", "of 4 bytes used", "adds 1048576", "delete", "runs/artifacts", "support@sparkwing.dev"} {
		if !strings.Contains(refused.Body.String(), want) {
			t.Errorf("quota refusal lacks %q: %s", want, refused.Body.String())
		}
	}
}

type lifecycleProbeObjects struct {
	*blob.Filesystem
	reads *int
}

func (o lifecycleProbeObjects) LogClassReady(context.Context, string) error {
	*o.reads++
	return errors.New("bucket has no lifecycle rule")
}

func TestLogSigningNeverReadsTheBucketLifecycle(t *testing.T) {
	e, _, raw := engineClaimHTTPFixture(t, []capability.Grant{capability.NodesClaim})
	fsObjects, err := blob.NewFilesystem(blob.FilesystemOptions{
		Directory: t.TempDir(), Endpoint: "https://controller.invalid", SigningKey: bytes.Repeat([]byte{41}, 32),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := fsObjects.Close(); err != nil {
			t.Error(err)
		}
	})
	reads := 0
	objects := lifecycleProbeObjects{Filesystem: fsObjects, reads: &reads}
	h := New(e.Store, nil).WithEngineController(e.EngineController).WithDataController(NewDataController(e.Store, DataController{Objects: objects})).Handler()
	response := engineClaimHTTP(t, h, raw, "POST", "/api/v1/runners/claim", `{"runner_version":"v1","kinds":["node"]}`, 200)
	var award controllerwire.ClaimResponse
	if err := json.Unmarshal(response.Body.Bytes(), &award); err != nil || award.Claim == nil {
		t.Fatalf("claim: %v", err)
	}
	claim := award.Claim
	engineAdmitBearer(t, e.Store, claim.Capability)
	engineClaimHTTP(t, h, claim.Capability, "POST", "/api/v1/runs/run/jobs/job/transition", `{"to":"running","cause":"start","source_attempt":0}`, 200)
	subject := blob.LogSubject{Kind: blob.LogJobAttempt, Team: "a", RunID: "run", Attempt: &runspec.AttemptIdentity{Team: "a", RunID: "run", NodeID: "job", Attempt: 1, Generation: claim.Binding.Generation}}
	for index := int64(1); index <= 3; index++ {
		encoded, err := json.Marshal(blob.LogSigningRequest{Subject: subject, Index: index, Size: 3, Digest: blob.Digest(strings.Repeat("a", 64))})
		if err != nil {
			t.Fatal(err)
		}
		engineClaimHTTP(t, h, claim.Capability, "POST", "/api/v1/runs/run/jobs/job/log-segments", string(encoded), http.StatusOK)
	}
	if reads != 0 {
		t.Fatalf("log signing read the bucket lifecycle %d times; a backstop rule is checked at startup only", reads)
	}
}

type storageFault struct {
	logseg.Uploader
	beforeManifest func()
	loseSealReply  bool
}

func (u storageFault) PutManifest(ctx context.Context, manifest logseg.Manifest) error {
	u.beforeManifest()
	err := u.Uploader.PutManifest(ctx, manifest)
	if err == nil && u.loseSealReply {
		return errors.New("connection reset after the seal was recorded")
	}
	return err
}

func TestRefusedLogObjectsSealTheStreamWithTheirCause(t *testing.T) {
	const (
		writeRefused = "upload failed: the controller could not write the object; its log names the cause"
		nameTaken    = "upload failed: a different object already has this name; if two job names differ only by letter case, rename one"
	)
	unavailable := func(t *testing.T, directory string, _ blob.LogSubject) {
		logs := filepath.Join(directory, "logs")
		if err := os.Rename(logs, logs+".away"); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if err := os.WriteFile(logs, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	taken := func(indexes ...int64) func(*testing.T, string, blob.LogSubject) {
		return func(t *testing.T, directory string, subject blob.LogSubject) {
			for _, index := range indexes {
				key, err := blob.LogObjectKey(subject, "r30", index)
				if err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(directory, filepath.FromSlash(key))
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("the other job's log"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	for _, test := range []struct {
		name, reason                  string
		beforeSegment, beforeManifest func(t *testing.T, directory string, subject blob.LogSubject)
		manifestStored, loseSealReply bool
		lines                         []string
	}{
		{name: "storage unavailable throughout", beforeSegment: unavailable, reason: writeRefused},
		{name: "storage fails reads and writes after a segment", beforeManifest: unavailable, reason: writeRefused, lines: []string{"output"}},
		{name: "another job holds every path", beforeSegment: taken(0, 1), reason: nameTaken},
		{name: "another job holds only the segment path", beforeSegment: taken(1), reason: nameTaken, manifestStored: true},
		{name: "another job holds only the manifest path", beforeSegment: taken(0), reason: nameTaken, lines: []string{"output"}},
		{name: "complete seal recorded but its reply lost", loseSealReply: true, lines: []string{"output"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			e, _, raw := engineClaimHTTPFixture(t, []capability.Grant{capability.NodesClaim})
			directory := t.TempDir()
			objects, err := blob.NewFilesystem(blob.FilesystemOptions{Directory: directory, Endpoint: "http://local", SigningKey: bytes.Repeat([]byte{42}, 32), LogNow: e.Store.LogUploadNow})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = objects.Close() })
			h := e.Server.WithDataObjects(objects).Handler()
			response := engineClaimHTTP(t, h, raw, "POST", "/api/v1/runners/claim", `{"runner_version":"v1","kinds":["node"]}`, http.StatusOK)
			var award controllerwire.ClaimResponse
			if err := json.Unmarshal(response.Body.Bytes(), &award); err != nil || award.Claim == nil {
				t.Fatalf("claim: %v", err)
			}
			claim := award.Claim
			engineAdmitBearer(t, e.Store, claim.Capability)
			engineClaimHTTP(t, h, claim.Capability, "POST", "/api/v1/runs/run/jobs/job/transition", `{"to":"running","cause":"start","source_attempt":0}`, http.StatusOK)
			host, err := client.NewNodeHostClient(client.EngineOptions{URL: "http://local", HTTP: &http.Client{Transport: localHostRoundTripper{h}}, Bearer: func(context.Context) (string, error) { return claim.Capability, nil }}, "run", "job")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = host.Close() })
			principal, err := host.Principal(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			subject := blob.LogSubject{Kind: blob.LogJobAttempt, Team: "a", RunID: "run", Attempt: &runspec.AttemptIdentity{Team: "a", RunID: "run", NodeID: "job", Attempt: 1, Generation: claim.Binding.Generation}}
			if test.beforeSegment != nil {
				test.beforeSegment(t, directory, subject)
			}
			uploader, err := host.LogUploader(t.Context(), principal, subject)
			if err != nil {
				t.Fatal(err)
			}
			sink, err := logseg.NewSink(t.Context(), storageFault{Uploader: uploader, loseSealReply: test.loseSealReply, beforeManifest: func() {
				if test.beforeManifest != nil {
					test.beforeManifest(t, directory, subject)
				}
			}}, logseg.Options{Subject: subject, Retries: 1})
			if err != nil {
				t.Fatal(err)
			}
			if err := sink.Append([]byte("output\n")); err != nil {
				t.Fatal(err)
			}
			if _, err := sink.Close(t.Context(), logseg.End{}); (err == nil) != test.manifestStored {
				t.Fatalf("close error = %v with manifest stored = %v", err, test.manifestStored)
			}
			if logs := filepath.Join(directory, "logs"); test.beforeManifest != nil {
				if err := errors.Join(os.Remove(logs), os.Rename(logs+".away", logs)); err != nil {
					t.Fatal(err)
				}
			}
			reader, _ := memberLogSearchReader(t, e.Store, objects)
			page, err := reader.ReadLogs(t.Context(), "run", controllerwire.LogQuery{Job: "job", NoEvents: true})
			if err != nil {
				t.Fatal(err)
			}
			var lines []string
			for _, record := range page.Records {
				lines = append(lines, record.Line)
			}
			var want []controllerwire.LogIncomplete
			if test.reason != "" {
				want = []controllerwire.LogIncomplete{{Subject: subject, Reason: test.reason}}
			}
			if !reflect.DeepEqual(page.Incomplete, want) || !slices.Equal(lines, test.lines) {
				t.Fatalf("incomplete logs = %+v lines = %q\nwant %+v lines = %q", page.Incomplete, lines, want, test.lines)
			}
		})
	}
}
