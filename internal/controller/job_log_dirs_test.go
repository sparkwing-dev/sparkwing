package controller

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/storage/logseg"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

type jobLogRun struct {
	e       *engineFixture
	objects *blob.Filesystem
	handler http.Handler
	claims  map[string]controllerwire.ClaimedUnit
}

func startJobLogRun(t *testing.T, jobs ...string) jobLogRun {
	t.Helper()
	e, _, _ := engineClaimHTTPFixture(t, []capability.Grant{capability.NodesClaim})
	engineSQL(t, e.Store, `DELETE FROM nodes WHERE team='a' AND run_id='run'`)
	for _, job := range jobs {
		spec, err := json.Marshal(map[string]string{"id": job})
		if err != nil {
			t.Fatal(err)
		}
		engineSQL(t, e.Store, `INSERT INTO nodes(team,run_id,node_id,status,ready_at,spec_json,execution_json) VALUES ('a','run',?,'pending',1,?,?)`, job, spec, []byte(`{}`))
	}
	engineAcceptedFixturePlan(t, e, "a", "run", jobs...)
	objects, err := blob.NewFilesystem(blob.FilesystemOptions{Directory: t.TempDir(), Endpoint: "http://local", SigningKey: bytes.Repeat([]byte{42}, 32), LogNow: e.Store.LogUploadNow})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := objects.Close(); err != nil {
			t.Error(err)
		}
	})
	run := jobLogRun{e: e, objects: objects, handler: e.Server.WithDataObjects(objects).Handler(), claims: map[string]controllerwire.ClaimedUnit{}}
	for i := range jobs {
		raw := engineHTTPRoot(t, e, "a", "runner-"+string(rune('a'+i)), []capability.Grant{capability.NodesClaim})
		response := engineClaimHTTP(t, run.handler, raw, "POST", "/api/v1/runners/claim", `{"runner_version":"v1","kinds":["node"]}`, http.StatusOK)
		var award controllerwire.ClaimResponse
		if err := json.Unmarshal(response.Body.Bytes(), &award); err != nil || award.Claim == nil {
			t.Fatalf("claim %d: %v", i, err)
		}
		engineAdmitBearer(t, e.Store, award.Claim.Capability)
		job := award.Claim.Binding.NodeID
		engineClaimHTTP(t, run.handler, award.Claim.Capability, "POST", "/api/v1/runs/run/jobs/"+url.PathEscape(job)+"/transition", `{"to":"running","cause":"start","source_attempt":0}`, http.StatusOK)
		run.claims[job] = *award.Claim
	}
	return run
}

func (r jobLogRun) subject(job string) blob.LogSubject {
	return blob.LogSubject{Kind: blob.LogJobAttempt, Team: "a", RunID: "run", Attempt: &runspec.AttemptIdentity{Team: "a", RunID: "run", NodeID: job, Attempt: 1, Generation: r.claims[job].Binding.Generation}}
}

func (r jobLogRun) uploader(t *testing.T, job string) logseg.Uploader {
	t.Helper()
	bearer := r.claims[job].Capability
	host, err := client.NewNodeHostClient(client.EngineOptions{URL: "http://local", HTTP: &http.Client{Transport: localHostRoundTripper{r.handler}}, Bearer: func(context.Context) (string, error) { return bearer, nil }}, "run", job)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := host.Close(); err != nil {
			t.Error(err)
		}
	})
	principal, err := host.Principal(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	uploader, err := host.LogUploader(t.Context(), principal, r.subject(job))
	if err != nil {
		t.Fatal(err)
	}
	return uploader
}

func (r jobLogRun) read(t *testing.T, job string) string {
	t.Helper()
	return engineClaimHTTP(t, r.handler, r.claims[job].Capability, "GET", "/api/v1/runs/run/jobs/"+url.PathEscape(job)+"/logs", "", http.StatusOK).Body.String()
}

func TestEveryJobNameKeepsItsOwnLogs(t *testing.T) {
	for name, jobs := range map[string][]string{
		"letter case":         {"Build", "build"},
		"300 bytes":           {strings.Repeat("a", 300)},
		"5000 bytes":          {strings.Repeat("b", 5000)},
		"258 bytes escaped":   {strings.Repeat("_", 86)},
		"windows device":      {"nul", "com1.log"},
		"trailing dot":        {"v1.", "v1"},
		"ordinary names":      {"build/linux", "build-linux", "build.linux"},
		"unicode letter case": {"É", "é"},
		"C1 control":          {"a\u0085b"},
	} {
		t.Run(name, func(t *testing.T) {
			run := startJobLogRun(t, jobs...)
			for i, job := range jobs {
				sink, err := logseg.NewSink(t.Context(), run.uploader(t, job), logseg.Options{Subject: run.subject(job), Retries: 1})
				if err != nil {
					t.Fatal(err)
				}
				if err := sink.Append([]byte("output of job " + string(rune('0'+i)) + "\n")); err != nil {
					t.Fatal(err)
				}
				manifest, err := sink.Close(t.Context(), logseg.End{})
				if err != nil || manifest.Status != logseg.StatusComplete {
					t.Errorf("job %d of %.20q: log upload status=%s reason=%q: %v", i, jobs, manifest.Status, manifest.Reason, err)
				}
			}
			for i, job := range jobs {
				if got, want := run.read(t, job), "output of job "+string(rune('0'+i))+"\n"; got != want {
					t.Errorf("job %d of %.20q: log = %q, want %q", i, jobs, got, want)
				}
			}
		})
	}
}

func gzipLogSegment(t *testing.T, n int, plain string) (logseg.Segment, []byte) {
	t.Helper()
	var compressed bytes.Buffer
	z := gzip.NewWriter(&compressed)
	if _, err := z.Write([]byte(plain)); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(compressed.Bytes())
	return logseg.Segment{N: n, Bytes: int64(len(plain)), StoredBytes: int64(compressed.Len()), SHA256: hex.EncodeToString(sum[:])}, compressed.Bytes()
}

func (r jobLogRun) openSlotWithStoredKey(t *testing.T, job string, index int64, body []byte, storedKey string) {
	t.Helper()
	sum := sha256.Sum256(body)
	encoded, err := json.Marshal(blob.LogSigningRequest{Subject: r.subject(job), Index: index, Size: int64(len(body)), Digest: blob.Digest(hex.EncodeToString(sum[:]))})
	if err != nil {
		t.Fatal(err)
	}
	engineClaimHTTP(t, r.handler, r.claims[job].Capability, "POST", "/api/v1/runs/run/jobs/"+job+"/log-segments", string(encoded), http.StatusOK)
	engineSQL(t, r.e.Store, `UPDATE log_slots SET object_key=? WHERE team='a' AND run_id='run' AND n=?`, storedKey, index)
}

func (r jobLogRun) storedKeys(t *testing.T, table string) []string {
	t.Helper()
	rows, err := teststore.SQL(t, r.e.Store).QueryContext(t.Context(), `SELECT object_key FROM `+table+` WHERE team='a' AND run_id='run' ORDER BY n`)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	return keys
}

const (
	escapedDeployDir = "logs/r30/teams/a/runs/run/jobs/Deploy/a1-g1/"
	hashedDeployDir  = "logs/r30/teams/a/runs/run/jobs/_h4c236daafb445f867f574918b3d07c901d73ac48d2ab87edb940b665d79e0039/a1-g1/"
)

// A job can hold slots an earlier controller opened under the escaped form of its name when a newer controller takes
// over. Each object stays under the key its slot stored, and the whole log reads back.
func TestRunningJobKeepsItsLogsAcrossAnUpgradeThatRenamesItsDirectory(t *testing.T) {
	first, firstBody := gzipLogSegment(t, 1, "before\n")
	second, secondBody := gzipLogSegment(t, 2, "after\n")
	for name, openedBefore := range map[string][]int64{
		"no slot":             {},
		"first segment":       {1},
		"manifest":            {0},
		"every slot":          {0, 1, 2},
		"a segment in flight": {2},
	} {
		t.Run(name, func(t *testing.T) {
			run := startJobLogRun(t, "Deploy")
			subject := run.subject("Deploy")
			manifest := logseg.Manifest{Subject: &subject, Status: logseg.StatusComplete}
			manifestBody, err := json.Marshal(manifest)
			if err != nil {
				t.Fatal(err)
			}
			files := []string{"manifest.json", "seg-000001.ndjson.gz", "seg-000002.ndjson.gz"}
			bodies := [][]byte{manifestBody, firstBody, secondBody}
			want := []string{hashedDeployDir + files[0], hashedDeployDir + files[1], hashedDeployDir + files[2]}
			for _, index := range openedBefore {
				want[index] = escapedDeployDir + files[index]
				run.openSlotWithStoredKey(t, "Deploy", index, bodies[index], want[index])
			}
			uploader := run.uploader(t, "Deploy")
			if err := uploader.PutSegment(t.Context(), first, firstBody); err != nil {
				t.Fatalf("first segment: %v", err)
			}
			if err := uploader.PutSegment(t.Context(), second, secondBody); err != nil {
				t.Fatalf("second segment: %v", err)
			}
			if err := uploader.PutManifest(t.Context(), manifest); err != nil {
				t.Fatalf("final commit: %v", err)
			}
			if got := run.storedKeys(t, "log_slots"); !slices.Equal(got, want) {
				t.Errorf("slot keys = %q, want %q", got, want)
			}
			if got := run.storedKeys(t, "log_segments"); !slices.Equal(got, want[1:]) {
				t.Errorf("segment keys = %q, want %q", got, want[1:])
			}
			for i, key := range want {
				object, err := run.objects.Get(t.Context(), key)
				if err != nil {
					t.Fatalf("object %s: %v", key, err)
				}
				stored, err := io.ReadAll(object)
				if err := errors.Join(err, object.Close()); err != nil || !bytes.Equal(stored, bodies[i]) {
					t.Errorf("object %s holds %d bytes, want %d: %v", key, len(stored), len(bodies[i]), err)
				}
			}
			if got := run.read(t, "Deploy"); got != "before\nafter\n" {
				t.Errorf("log = %q, want %q", got, "before\nafter\n")
			}
		})
	}
}

// A runner from an earlier release sends the key it computed itself, in the escaped form.
func TestLogCommitTakesTheKeyFromTheSlotNotTheRunner(t *testing.T) {
	for name, sent := range map[string]string{
		"runner sends no key":       "",
		"older runner's key":        escapedDeployDir + "seg-000001.ndjson.gz",
		"key of another job":        "logs/r30/teams/a/runs/run/jobs/other/a1-g1/seg-000001.ndjson.gz",
		"key the controller stored": hashedDeployDir + "seg-000001.ndjson.gz",
	} {
		t.Run(name, func(t *testing.T) {
			run := startJobLogRun(t, "Deploy")
			segment, body := gzipLogSegment(t, 1, "output\n")
			want := hashedDeployDir + "seg-000001.ndjson.gz"
			run.openSlotWithStoredKey(t, "Deploy", 1, body, want)
			sum := sha256.Sum256(body)
			signed, headers, err := run.objects.SignLogPut(t.Context(), want, int64(len(body)), blob.Digest(hex.EncodeToString(sum[:])), teststore.Now(run.e.Store).Add(time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodPut, signed, bytes.NewReader(body))
			for key, value := range headers {
				request.Header.Set(key, value)
			}
			stored := httptest.NewRecorder()
			run.handler.ServeHTTP(stored, request)
			if stored.Code != http.StatusCreated {
				t.Fatalf("log PUT = %d", stored.Code)
			}
			commit, err := json.Marshal(logCommitRequest{Subject: run.subject("Deploy"), Segments: []runstate.Segment{{Index: 1, Size: segment.Bytes, StoredBytes: segment.StoredBytes, Digest: segment.SHA256, ObjectKey: sent}}})
			if err != nil {
				t.Fatal(err)
			}
			engineClaimHTTP(t, run.handler, run.claims["Deploy"].Capability, "POST", "/api/v1/runs/run/jobs/Deploy/log-manifest", string(commit), http.StatusOK)
			if got := run.storedKeys(t, "log_segments"); !slices.Equal(got, []string{want}) {
				t.Errorf("segment keys = %q, want %q", got, want)
			}
			if got := run.read(t, "Deploy"); got != "output\n" {
				t.Errorf("log = %q, want %q", got, "output\n")
			}
		})
	}
}

func TestLogSigningRefusalNamesTheFieldAtFault(t *testing.T) {
	run := startJobLogRun(t, "deploy")
	valid := blob.Digest(strings.Repeat("a", 64))
	for _, tc := range []struct {
		request blob.LogSigningRequest
		want    string
	}{
		{blob.LogSigningRequest{Index: -1, Size: 1, Digest: valid}, "index -1"},
		{blob.LogSigningRequest{Index: 1, Size: limits.LogSegmentUploadBytes + 1, Digest: valid}, fmt.Sprint(limits.LogSegmentUploadBytes)},
		{blob.LogSigningRequest{Index: 0, Size: limits.LogManifestBytes + 1, Digest: valid}, fmt.Sprint(limits.LogManifestBytes)},
		{blob.LogSigningRequest{Index: 1, Size: 1, Digest: "short"}, `invalid digest \"short\"`},
	} {
		tc.request.Subject = run.subject("deploy")
		body, err := json.Marshal(tc.request)
		if err != nil {
			t.Fatal(err)
		}
		response := engineClaimHTTP(t, run.handler, run.claims["deploy"].Capability, "POST", "/api/v1/runs/run/jobs/deploy/log-segments", string(body), http.StatusBadRequest)
		if !strings.Contains(response.Body.String(), tc.want) {
			t.Errorf("signing refusal %s does not name %q", response.Body, tc.want)
		}
	}
}

func TestLogCommitRefusesASegmentIndexNoSlotCanHave(t *testing.T) {
	run := startJobLogRun(t, "deploy")
	for _, index := range []int64{-1, 0, int64(limits.MaxLogSegmentNumber) + 1} {
		commit, err := json.Marshal(logCommitRequest{Subject: run.subject("deploy"), Segments: []runstate.Segment{{Index: index}}})
		if err != nil {
			t.Fatal(err)
		}
		response := engineClaimHTTP(t, run.handler, run.claims["deploy"].Capability, "POST", "/api/v1/runs/run/jobs/deploy/log-manifest", string(commit), http.StatusBadRequest)
		if !strings.Contains(response.Body.String(), fmt.Sprintf("invalid segment index %d", index)) {
			t.Errorf("commit of segment %d = %s, want an invalid index", index, response.Body)
		}
	}
}
