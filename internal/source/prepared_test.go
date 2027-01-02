package source_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/engine"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/secrets"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	"github.com/sparkwing-dev/sparkwing/internal/source/sourcetest"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

type preparedStorage struct {
	blob.DataSigner
	blob.RecordStore
	intent    blob.UploadIntent
	body      []byte
	record    blob.Record
	missing   bool
	corrupt   bool
	inherited bool
	denied    error
}

func (s *preparedStorage) Upload(_ context.Context, in blob.UploadIntent) (blob.UploadTicket, error) {
	s.intent = in
	return blob.UploadTicket{ID: "upload", Transfer: blob.SignedTransfer{Digest: in.Digest, Size: in.Size}}, nil
}

func (s *preparedStorage) Commit(_ context.Context, _ blob.CommitUpload) (blob.Receipt, error) {
	return blob.Receipt{Identity: s.intent.Identity, Digest: s.intent.Digest}, nil
}

func (s *preparedStorage) Download(_ context.Context, req blob.GetRequest) (blob.SignedTransfer, error) {
	if s.denied != nil {
		return blob.SignedTransfer{}, s.denied
	}
	if s.missing {
		return blob.SignedTransfer{}, blob.ErrNotFound
	}
	return blob.SignedTransfer{Digest: req.Digest, Size: int64(len(s.body))}, nil
}

func (s *preparedStorage) Transfer(_ context.Context, _ blob.SignedTransfer, body io.Reader) (io.ReadCloser, error) {
	if body != nil {
		var err error
		s.body, err = io.ReadAll(body)
		return io.NopCloser(bytes.NewReader(nil)), err
	}
	data := bytes.Clone(s.body)
	if s.corrupt {
		data[len(data)/2] ^= 1
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (s *preparedStorage) CommitRecord(_ context.Context, req blob.CommitRecordRequest) (blob.Record, error) {
	s.record = blob.Record{Key: req.Key, Digest: req.Digest}
	return s.record, nil
}

func (s *preparedStorage) LookupRecord(_ context.Context, _ blob.RecordLookup) (blob.RecordLookupResult, error) {
	return blob.RecordLookupResult{Found: s.record.Digest != "", PreparedParent: s.inherited, Record: s.record}, nil
}

type preparedFixture struct {
	spec     source.Spec
	options  source.Options
	storage  *preparedStorage
	installs int
	resolver *engineResolver
}

func newPreparedFixture(t *testing.T, sdk engineid.SDKKind) *preparedFixture {
	t.Helper()
	dir, sha := sourcetest.Repository(t)
	options, resolver, _ := acquisitionOptions(t, filepath.Join(dir, ".sparkwing"))
	resolver.resolved.Identity.Pin.SDK = sdk
	f := &preparedFixture{spec: source.Spec{RepoKey: "local:" + dir, LocalCheckout: dir, SHA: sha}, options: options, resolver: resolver, storage: &preparedStorage{}}
	f.options.Workspace = t.TempDir()
	f.options.SDK = sdk
	f.options.Base = procenv.Base{Local: true, Captured: os.Environ()}
	f.options.ReadPin = func(_ string, _ engineid.SDKKind) (engineid.Pin, error) { return f.resolver.resolved.Identity.Pin, nil }
	f.options.InstallSDK = func(_ context.Context, _ engine.Resolved, req engine.SDKInstallRequest) (engine.SDKCommand, error) {
		f.installs++
		directory := filepath.Join(req.Directory, req.PipelineDir)
		command := filepath.Join(t.TempDir(), "entry")
		if sdk == engineid.TypeScriptSDK {
			module := filepath.Join(directory, "node_modules", "prepared-dependency")
			if err := os.MkdirAll(module, 0o700); err != nil {
				t.Fatal(err)
			}
			sourcetest.Write(t, filepath.Join(module, "index.js"), "module.exports='prepared execution';\n")
			command = filepath.Join(directory, "main.cjs")
			sourcetest.Write(t, command, "console.log(require('prepared-dependency'));\n")
			node, err := exec.LookPath("node")
			if err != nil {
				t.Fatal(err)
			}
			return engine.SDKCommand{Directory: directory, Command: []string{node, command}}, nil
		}
		if err := os.WriteFile(command, []byte("#!/bin/sh\nprintf 'prepared execution\\n'\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		return engine.SDKCommand{Directory: directory, Command: []string{command}}, nil
	}
	identity := blob.UploadIdentity{Kind: blob.UploadOwnerUnit, Team: "team", RunID: "run", Principal: "owner", CapabilityRef: "cap", Unit: runspec.Optional[blob.UploadUnit]{Set: true, Value: blob.UploadUnit{Kind: blob.UploadPlanUnit, ID: "run", Generation: 1}}}
	f.options.Prepared = &source.Prepared{Bytes: blob.NewSignedStore(blob.SignedStoreOptions{Signer: f.storage, HTTPClient: f.storage}), Records: f.storage, Authority: blob.Authority{Upload: runspec.Optional[blob.UploadIdentity]{Set: true, Value: identity}}, Key: blob.PreparedRecordKey("team", "run", runspec.RepoKey(f.spec.RepoKey), "pipeline"), RequestHash: "sealed-request", Publish: true}
	return f
}

func (f *preparedFixture) publish(t *testing.T) {
	t.Helper()
	entry, err := source.Acquire(t.Context(), f.spec, f.options)
	if err != nil {
		t.Fatal(err)
	}
	if err := entry.Close(); err != nil {
		t.Fatal(err)
	}
	if len(f.storage.body) == 0 || f.storage.record.Digest == "" {
		t.Fatal("planning did not publish prepared bytes and record")
	}
	f.spec.Engine = &f.resolver.resolved.Identity
	f.options.Prepared.Publish = false
}

func assertPreparedExecution(t *testing.T, entry *source.Entry) {
	t.Helper()
	command := exec.CommandContext(t.Context(), entry.Command[0], entry.Command[1:]...)
	command.Dir = entry.Directory
	output, err := command.CombinedOutput()
	if err != nil || string(output) != "prepared execution\n" {
		t.Fatalf("restored command output=%q err=%v", output, err)
	}
}

func TestAcquirePreparedRestoresExecutableWithoutSourceOrInstaller(t *testing.T) {
	for _, sdk := range []engineid.SDKKind{engineid.GoSDK, engineid.TypeScriptSDK} {
		t.Run(string(sdk), func(t *testing.T) {
			f := newPreparedFixture(t, sdk)
			f.options.Base.TempDir = t.TempDir()
			f.publish(t)
			if err := os.RemoveAll(f.options.Base.TempDir); err != nil {
				t.Fatal(err)
			}
			f.options.Base.TempDir = t.TempDir()
			if sdk == engineid.TypeScriptSDK {
				f.options.SDK = ""
			}
			if err := os.RemoveAll(f.spec.LocalCheckout); err != nil {
				t.Fatal(err)
			}
			f.options.InstallSDK = func(context.Context, engine.Resolved, engine.SDKInstallRequest) (engine.SDKCommand, error) {
				t.Fatal("restoration ran installer")
				return engine.SDKCommand{}, nil
			}
			entry, err := source.Acquire(t.Context(), f.spec, f.options)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := entry.Close(); err != nil {
					t.Error(err)
				}
			}()
			if entry.SHA != f.spec.SHA || entry.CheckoutDirectory() == f.spec.LocalCheckout || f.installs != 1 {
				t.Fatalf("restored entry=%+v installs=%d", entry, f.installs)
			}
			assertPreparedExecution(t, entry)
		})
	}
}

// v099Record rewrites the published archive into the shape v0.99.0 stored, whose source carried two more fields.
func (f *preparedFixture) v099Record(t *testing.T) {
	t.Helper()
	compressed, err := gzip.NewReader(bytes.NewReader(f.storage.body))
	if err != nil {
		t.Fatal(err)
	}
	reader := tar.NewReader(compressed)
	var body bytes.Buffer
	gz := gzip.NewWriter(&body)
	writer := tar.NewWriter(gz)
	rewritten := false
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		if header.Name == "prepared.json" {
			var manifest map[string]json.RawMessage
			if err := json.Unmarshal(content, &manifest); err != nil {
				t.Fatal(err)
			}
			inputs := bytes.Replace(manifest["Inputs"], []byte(`,"BundleDigest":`), []byte(`,"NoBincache":false,"HashAllFiles":false,"BundleDigest":`), 1)
			rewritten = !bytes.Equal(inputs, manifest["Inputs"])
			sum := sha256.Sum256(inputs)
			manifest["Inputs"] = inputs
			manifest["Key"] = json.RawMessage(`"` + hex.EncodeToString(sum[:]) + `"`)
			if content, err = json.Marshal(manifest); err != nil {
				t.Fatal(err)
			}
			header.Size = int64(len(content))
		}
		if err := writer.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(writer.Close(), gz.Close()); err != nil {
		t.Fatal(err)
	}
	if !rewritten {
		t.Fatal("published record has no source to rewrite")
	}
	sum := sha256.Sum256(body.Bytes())
	f.storage.body, f.storage.record.Digest = body.Bytes(), blob.Digest(hex.EncodeToString(sum[:]))
}

func TestAcquirePreparedRestoresRecordWrittenByV099(t *testing.T) {
	for _, parent := range []bool{false, true} {
		t.Run(fmt.Sprintf("parent=%t", parent), func(t *testing.T) {
			f := newPreparedFixture(t, engineid.GoSDK)
			f.publish(t)
			f.v099Record(t)
			if parent {
				f.storage.inherited = true
				f.options.Prepared.RequestHash = "child-request"
			}
			entry, err := source.Acquire(t.Context(), f.spec, f.options)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := entry.Close(); err != nil {
					t.Error(err)
				}
			}()
			if f.installs != 1 {
				t.Fatalf("stored preparation was rebuilt: installs=%d", f.installs)
			}
			assertPreparedExecution(t, entry)
		})
	}
}

func TestAcquirePreparationTimingsExcludeSourceAndDiagnostics(t *testing.T) {
	f := newPreparedFixture(t, engineid.GoSDK)
	var receipts []source.Timing
	f.options.Timing = func(_ context.Context, timing source.Timing) { receipts = append(receipts, timing) }
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	f.publish(t)
	f.options.Prepared.Key.Scope.Key = "child-run"
	f.options.Prepared.Key.Scope.Pipeline = "child-pipeline"
	f.storage.record.Key = f.options.Prepared.Key
	f.storage.inherited = true
	f.options.Prepared.RequestHash = "child-seal"
	entry, err := source.Acquire(t.Context(), f.spec, f.options)
	if err != nil {
		t.Fatal(err)
	}
	if err := entry.Close(); err != nil {
		t.Fatal(err)
	}
	for _, stage := range []string{"restore", "checkout", "engine", "sdk_install", "publish"} {
		if !strings.Contains(logs.String(), `"stage":"`+stage+`"`) {
			t.Fatalf("missing %s timing: %s", stage, &logs)
		}
	}
	if len(receipts) != 7 || receipts[5].Stage != "engine" || receipts[6].Stage != "restore" || !receipts[6].Reused {
		t.Fatalf("missing stage or reuse receipts: %+v", receipts)
	}
	for _, receipt := range receipts {
		if receipt.StartedAt.IsZero() || receipt.DurationMS < 0 || !receipt.Success {
			t.Fatalf("invalid timing: %+v", receipt)
		}
	}
	if f.installs != 1 || !strings.Contains(logs.String(), `"reused":true`) || strings.Contains(logs.String(), f.spec.LocalCheckout) {
		t.Fatalf("installs=%d logs=%s", f.installs, &logs)
	}
	logs.Reset()
	f.storage.record = blob.Record{}
	f.options.InstallSDK = func(context.Context, engine.Resolved, engine.SDKInstallRequest) (engine.SDKCommand, error) {
		return engine.SDKCommand{}, errors.New("private-compiler-diagnostic")
	}
	if _, err := source.Acquire(t.Context(), f.spec, f.options); err == nil {
		t.Fatal("failed install succeeded")
	}
	if strings.Contains(logs.String(), "private-compiler-diagnostic") || !strings.Contains(logs.String(), `"success":false`) {
		t.Fatalf("unsafe or missing failure timing: %s", &logs)
	}
	last := receipts[len(receipts)-1]
	body, err := json.Marshal(receipts)
	if err != nil || last.Stage != "sdk_install" || last.Success || bytes.Contains(body, []byte("private-compiler-diagnostic")) || bytes.Contains(body, []byte(f.spec.LocalCheckout)) {
		t.Fatalf("unsafe or missing failure receipt: %s %v", body, err)
	}
}

func TestAcquirePreparedRestoresWithExpandedCheckoutDefaults(t *testing.T) {
	f := newPreparedFixture(t, engineid.GoSDK)
	if err := json.Unmarshal([]byte(`{"policy":{},"origins":null}`), &f.spec.Checkout); err != nil {
		t.Fatal(err)
	}
	f.publish(t)
	if err := json.Unmarshal([]byte(`{
		"policy":{"full_history":false,"depth":1,"tags":false,"submodules":false,"lfs":false},
		"origins":{
			"depth":{"layer":"default","file":"","key":"source.depth"},
			"full_history":{"layer":"default","file":"","key":"source.full_history"},
			"tags":{"layer":"default","file":"","key":"source.tags"},
			"submodules":{"layer":"default","file":"","key":"source.submodules"},
			"lfs":{"layer":"default","file":"","key":"source.lfs"}
		}
	}`), &f.spec.Checkout); err != nil {
		t.Fatal(err)
	}
	entry, err := source.Acquire(t.Context(), f.spec, f.options)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := entry.Close(); err != nil {
			t.Error(err)
		}
	}()
	if f.installs != 1 || entry.CheckoutDirectory() == f.spec.LocalCheckout {
		t.Fatalf("expanded checkout defaults rebuilt preparation: installs=%d", f.installs)
	}
	assertPreparedExecution(t, entry)
}

func TestAcquirePreparedFallsBackForDifferentInputsAndAbsentBytes(t *testing.T) {
	for _, change := range []string{"environment", "source", "checkout depth", "checkout submodules", "engine", "request", "missing object", "missing record"} {
		t.Run(change, func(t *testing.T) {
			f := newPreparedFixture(t, engineid.GoSDK)
			f.publish(t)
			switch change {
			case "environment":
				f.options.Base.Captured = append(f.options.Base.Captured, "HOME="+t.TempDir())
			case "source":
				f.spec.DefaultBranch = "another-branch"
			case "checkout depth":
				f.spec.Checkout.Policy = nodewire.SourceSpec{Depth: new(0)}
			case "checkout submodules":
				f.spec.Checkout.Policy = nodewire.SourceSpec{Submodules: new(true)}
			case "engine":
				identity := f.resolver.resolved.Identity
				identity.ManifestDigest = "another-engine"
				f.spec.Engine = &identity
				f.resolver.resolved.Identity = identity
			case "request":
				f.options.Prepared.RequestHash = "another-request"
			case "missing object":
				f.storage.missing = true
			case "missing record":
				f.storage.record = blob.Record{}
			}
			entry, err := source.Acquire(t.Context(), f.spec, f.options)
			if err != nil {
				t.Fatal(err)
			}
			if err := entry.Close(); err != nil {
				t.Fatal(err)
			}
			if f.installs != 2 {
				t.Fatalf("changed %s reused preparation: installs=%d", change, f.installs)
			}
		})
	}
}

func TestAcquirePreparedRejectsCorruptOrUnauthorizedBytesBeforeInstall(t *testing.T) {
	for _, failure := range []string{"corrupt", "authority", "record key"} {
		t.Run(failure, func(t *testing.T) {
			f := newPreparedFixture(t, engineid.GoSDK)
			f.publish(t)
			want := blob.ErrIntegrity
			switch failure {
			case "corrupt":
				f.storage.corrupt = true
			case "authority":
				want = blob.ErrDigestNotReadable
				f.storage.denied = want
			case "record key":
				f.storage.record.Key.Scope.Key = "other-run"
			}
			f.resolver.calls = nil
			entry, err := source.Acquire(t.Context(), f.spec, f.options)
			if !errors.Is(err, want) || entry != nil || f.installs != 1 || len(f.resolver.calls) != 0 {
				t.Fatalf("entry=%v err=%v installs=%d engine calls=%v", entry, err, f.installs, f.resolver.calls)
			}
		})
	}
}

func TestAcquireParentPreparationRebuildsMismatchesAndRejectsCorruption(t *testing.T) {
	for _, change := range []string{"environment", "source", "checkout policy", "engine", "target", "corrupt"} {
		t.Run(change, func(t *testing.T) {
			f := newPreparedFixture(t, engineid.GoSDK)
			f.publish(t)
			f.storage.inherited = true
			f.options.Prepared.RequestHash = "child-seal"
			switch change {
			case "environment":
				f.options.Base.Captured = append(f.options.Base.Captured, "HOME="+t.TempDir())
			case "source":
				f.spec.DefaultBranch = "another-branch"
			case "checkout policy":
				f.spec.Checkout.Policy.Tags = new(true)
			case "engine":
				identity := f.resolver.resolved.Identity
				identity.ManifestDigest = "another-engine"
				f.spec.Engine = &identity
				f.resolver.resolved.Identity = identity
			case "target":
				f.options.Target.GOARCH = "arm64"
				f.resolver.resolved.Target = f.options.Target
			case "corrupt":
				f.storage.corrupt = true
			}
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })
			entry, err := source.Acquire(t.Context(), f.spec, f.options)
			if change == "corrupt" {
				if !errors.Is(err, blob.ErrIntegrity) || entry != nil || f.installs != 1 {
					t.Fatalf("corrupt preparation: entry=%v err=%v installs=%d", entry, err, f.installs)
				}
				return
			}
			if err != nil || entry == nil || f.installs != 2 {
				t.Fatalf("changed %s: entry=%v err=%v installs=%d", change, entry, err, f.installs)
			}
			defer func() {
				if err := entry.Close(); err != nil {
					t.Error(err)
				}
			}()
			assertPreparedExecution(t, entry)
			if !strings.Contains(logs.String(), "skipping parent preparation:") {
				t.Fatalf("changed %s has no mismatch reason: %s", change, &logs)
			}
		})
	}
}

func TestAcquirePreparedPreservesSeparatePipelineSource(t *testing.T) {
	f := newPreparedFixture(t, engineid.GoSDK)
	pipelineSHA := f.spec.SHA
	sourcetest.Write(t, filepath.Join(f.spec.LocalCheckout, "source.txt"), "new source\n")
	sourcetest.Git(t, f.spec.LocalCheckout, "add", ".")
	sourcetest.Git(t, f.spec.LocalCheckout, "commit", "-qm", "source revision")
	f.spec.SHA = sourcetest.Git(t, f.spec.LocalCheckout, "rev-parse", "HEAD")
	f.spec.PipelineSHA = pipelineSHA
	f.publish(t)
	if err := os.RemoveAll(f.spec.LocalCheckout); err != nil {
		t.Fatal(err)
	}
	entry, err := source.Acquire(t.Context(), f.spec, f.options)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := entry.Close(); err != nil {
			t.Error(err)
		}
	}()
	data, err := os.ReadFile(filepath.Join(entry.CheckoutDirectory(), "source.txt"))
	if err != nil || string(data) != "new source\n" {
		t.Fatalf("source revision: %q %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(entry.Directory, "..", "source.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pipeline source contains later source revision: %v", err)
	}
	assertPreparedExecution(t, entry)
}

func TestAcquirePreparedRestoresAfterGitCredentialRevocation(t *testing.T) {
	f := newPreparedFixture(t, engineid.GoSDK)
	original := f.spec.LocalCheckout
	const remote = "https://8.8.8.8/team/repo"
	sourcetest.Remote(t, map[string]string{remote: original})
	f.spec.LocalCheckout = ""
	f.spec.RepoKey = "git:8.8.8.8/team/repo"
	f.spec.RemoteURL = remote
	f.options.Base = procenv.Base{Ambient: sourcetest.Environment(t), Masker: secrets.NewMasker()}
	authority := &access{credential: source.Credential{Kind: "https", Host: "8.8.8.8", Username: "source", Secret: "private-source-password"}}
	f.options.Access = authority
	f.publish(t)
	if authority.calls != 1 {
		t.Fatalf("planning credential calls=%d", authority.calls)
	}
	authority.err = errors.New("source credential revoked")
	if err := os.RemoveAll(original); err != nil {
		t.Fatal(err)
	}
	entry, err := source.Acquire(t.Context(), f.spec, f.options)
	if err != nil {
		t.Fatal(err)
	}
	if err := entry.Close(); err != nil {
		t.Fatal(err)
	}
	if authority.calls != 1 || f.installs != 1 {
		t.Fatalf("restoration requested source: credentials=%d installs=%d", authority.calls, f.installs)
	}
}

func TestAcquirePreparedRealGoBuildTiming(t *testing.T) {
	f := newPreparedFixture(t, engineid.GoSDK)
	sourcetest.Write(t, filepath.Join(f.spec.LocalCheckout, ".sparkwing", "pipeline.go"), "package main\nimport \"fmt\"\nfunc main() { fmt.Println(\"prepared execution\") }\n")
	f.options.InstallSDK = func(ctx context.Context, _ engine.Resolved, req engine.SDKInstallRequest) (engine.SDKCommand, error) {
		f.installs++
		directory := filepath.Join(req.Directory, req.PipelineDir)
		executable := filepath.Join(t.TempDir(), "pipeline")
		build := exec.CommandContext(ctx, "go", "build", "-o", executable, "pipeline.go")
		build.Dir, build.Env = directory, req.Environment
		if output, err := build.CombinedOutput(); err != nil {
			return engine.SDKCommand{}, fmt.Errorf("build fixture: %w: %s", err, output)
		}
		return engine.SDKCommand{Directory: directory, Command: []string{executable}}, nil
	}
	started := time.Now()
	f.publish(t)
	fresh := time.Since(started)
	f.options.Prepared.Key.Scope.Key = "child-run"
	f.options.Prepared.Key.Scope.Pipeline = "child-pipeline"
	f.storage.record.Key = f.options.Prepared.Key
	f.storage.inherited = true
	f.options.Prepared.RequestHash = "child-seal"
	f.options.Prepared.Publish = true
	f.spec.Engine = nil
	if err := os.RemoveAll(f.spec.LocalCheckout); err != nil {
		t.Fatal(err)
	}
	started = time.Now()
	restored, err := source.Acquire(t.Context(), f.spec, f.options)
	restore := time.Since(started)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := restored.Close(); err != nil {
			t.Error(err)
		}
	}()
	assertPreparedExecution(t, restored)
	if f.installs != 1 {
		t.Fatalf("installs=%d, want one real Go build", f.installs)
	}
	t.Logf("real Go fixture, shared warm build cache: parent Acquire+publication=%s; inherited child Acquire=%s; installs=%d", fresh, restore, f.installs)
}

func TestAcquirePreparedRestoresPlanningOwnerAfterRestart(t *testing.T) {
	f := newPreparedFixture(t, engineid.GoSDK)
	f.publish(t)
	published := bytes.Clone(f.storage.body)
	record := f.storage.record
	f.spec.Engine = nil
	f.options.Prepared.Publish = true
	if err := os.RemoveAll(f.spec.LocalCheckout); err != nil {
		t.Fatal(err)
	}
	entry, err := source.Acquire(t.Context(), f.spec, f.options)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := entry.Close(); err != nil {
			t.Error(err)
		}
	}()
	if f.installs != 1 || f.storage.record != record || !bytes.Equal(f.storage.body, published) {
		t.Fatalf("planner restart rebuilt or republished: installs=%d record=%+v", f.installs, f.storage.record)
	}
	assertPreparedExecution(t, entry)
}

func TestAcquirePreparedSkipsUnsafeCheckout(t *testing.T) {
	for _, target := range []string{"/outside", "../outside"} {
		t.Run(target, func(t *testing.T) {
			f := newPreparedFixture(t, engineid.GoSDK)
			if err := os.Symlink(target, filepath.Join(f.spec.LocalCheckout, "unsafe")); err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })
			for attempt := range 2 {
				entry, err := source.Acquire(t.Context(), f.spec, f.options)
				if err != nil {
					t.Fatal(err)
				}
				assertPreparedExecution(t, entry)
				if err := entry.Close(); err != nil {
					t.Fatal(err)
				}
				if len(f.storage.body) != 0 || f.storage.record.Digest != "" {
					t.Fatal("unsafe checkout published prepared bytes or record")
				}
				if f.installs != attempt+1 {
					t.Fatalf("installs=%d, want fresh preparation", f.installs)
				}
				f.options.Prepared.Publish = false
			}
			if strings.Count(logs.String(), "skipping prepared pipeline publication:") != 1 {
				t.Fatalf("expected one skipped publication: %s", logs.String())
			}
		})
	}
}
