package nodehost

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

type cacheLine struct{ level, message string }

func recordCacheLines(lines *[]cacheLine) CacheReporter {
	return func(level, message string, _ error) { *lines = append(*lines, cacheLine{level, message}) }
}

func TestDepcacheReportsOneOutcomePerCache(t *testing.T) {
	key := `[0-9a-f]{12}`
	for _, tc := range []struct {
		name    string
		before  func(t *testing.T, input NodeInput, adapter DepcacheRecords, backend *depcacheBackendFixture, job nodewire.JobSpec)
		during  func(t *testing.T, workspace string)
		outcome runstate.NodeState
		level   string
		want    string
	}{
		{name: "miss_saved", during: writeVendor, outcome: runstate.NodeSuccess, level: "info", want: `^cache dependencies \(vendor\): miss \(key ` + key + `\); saved \d+ B$`},
		{name: "hit", before: seedDepcache, outcome: runstate.NodeSuccess, level: "info", want: `^cache dependencies \(vendor\): hit \(key ` + key + `\); restored$`},
		{name: "present", before: func(t *testing.T, input NodeInput, _ DepcacheRecords, _ *depcacheBackendFixture, _ nodewire.JobSpec) {
			writePublishedFile(t, input.Entry.Directory, "vendor/old", "warm", 0o600)
		}, outcome: runstate.NodeSuccess, level: "info", want: `^cache dependencies \(vendor\): present on this host \(key ` + key + `\); not restored or saved$`},
		{name: "empty", outcome: runstate.NodeSuccess, level: "info", want: `^cache dependencies \(vendor\): miss \(key ` + key + `\); nothing to save, the cache directory is empty after the job$`},
		{name: "job_failed", during: writeVendor, outcome: runstate.NodeFailed, level: "info", want: `^cache dependencies \(vendor\): miss \(key ` + key + `\); not saved because the job did not succeed$`},
		{name: "restore_failed", before: func(t *testing.T, input NodeInput, adapter DepcacheRecords, backend *depcacheBackendFixture, job nodewire.JobSpec) {
			seedDepcache(t, input, adapter, backend, job)
			backend.mode = "lookup"
		}, during: writeVendor, outcome: runstate.NodeSuccess, level: "warn", want: `^cache dependencies \(vendor\): restore failed \(key ` + key + `\); ran cold; saved \d+ B$`},
		{name: "no_key_file", before: func(t *testing.T, input NodeInput, _ DepcacheRecords, _ *depcacheBackendFixture, _ nodewire.JobSpec) {
			if err := os.Remove(filepath.Join(input.Entry.Directory, "lockfile")); err != nil {
				t.Fatal(err)
			}
		}, outcome: runstate.NodeSuccess, level: "warn", want: `^cache dependencies \(vendor\): no key file \(lockfile\) in the checkout; running uncached$`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input, adapter, backend, job := depcacheFixture(t)
			if tc.before != nil {
				tc.before(t, input, adapter, backend, job)
			}
			var lines []cacheLine
			finish, err := adapter.Prepare(t.Context(), input, job, recordCacheLines(&lines))
			if err != nil || finish == nil {
				t.Fatalf("prepare=%v", err)
			}
			if tc.during != nil {
				tc.during(t, input.Entry.Directory)
			}
			result := runstate.NodeResult{Outcome: tc.outcome}
			if err := finish(t.Context(), input, &result); err != nil {
				t.Fatal(err)
			}
			if len(lines) != 1 || lines[0].level != tc.level || !regexp.MustCompile(tc.want).MatchString(lines[0].message) {
				t.Fatalf("cache lines = %+v, want one %s line matching %s", lines, tc.level, tc.want)
			}
		})
	}
}

func TestDepcacheIsSavedOnlyByARunOfEveryStep(t *testing.T) {
	for _, tc := range stepSelections {
		t.Run(tc.name, func(t *testing.T) {
			full, adapter, backend, job := depcacheFixture(t)
			job.Steps = twoStepJob
			selected := full
			selectSteps(t, &selected, func(spec *runspec.Spec) { tc.set(&spec.Resolved.Settings.Options) })
			var lines []cacheLine
			finish, err := adapter.Prepare(t.Context(), selected, job, recordCacheLines(&lines))
			if err != nil || finish == nil {
				t.Fatalf("prepare=%v", err)
			}
			writeVendor(t, full.Entry.Directory)
			if err := finish(t.Context(), selected, &runstate.NodeResult{Outcome: runstate.NodeSuccess}); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(filepath.Join(full.Entry.Directory, "vendor")); err != nil {
				t.Fatal(err)
			}
			if _, err := adapter.Prepare(t.Context(), full, job, nil); err != nil {
				t.Fatal(err)
			}
			_, err = os.Stat(filepath.Join(full.Entry.Directory, "vendor/module/file"))
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
			if restored := err == nil; restored != tc.saves || len(backend.puts) > 0 != tc.saves {
				t.Errorf("next full run restored the directory = %t after %d uploads, want %t", restored, len(backend.puts), tc.saves)
			}
			want := `^cache dependencies \(vendor\): miss \(key [0-9a-f]{12}\); not saved because this run was told to skip steps$`
			if tc.saves {
				want = `^cache dependencies \(vendor\): miss \(key [0-9a-f]{12}\); saved \d+ B$`
			}
			if len(lines) != 1 || lines[0].level != "info" || !regexp.MustCompile(want).MatchString(lines[0].message) {
				t.Errorf("cache lines = %+v, want one info line matching %s", lines, want)
			}
		})
	}
}

func writeVendor(t *testing.T, workspace string) {
	writePublishedFile(t, workspace, "vendor/module/file", "downloaded dependency", 0o644)
}

func TestCacheReporterWritesJobLogAndAnnotation(t *testing.T) {
	var frames []nodewire.FrameLog
	var annotations []nodewire.Annotation
	h := &nodeExecutor{deps: ExecutorDependencies{
		Log: func(_ context.Context, _ NodeInput, frame nodewire.FrameLog) error {
			frames = append(frames, frame)
			return nil
		},
		Annotate: func(_ context.Context, _ NodeInput, body nodewire.AnnotationRequest) error {
			annotations = append(annotations, body.Annotation)
			return nil
		},
	}}
	h.cacheReporter(t.Context(), &NodeInput{}, nil)("info", "cache npm: hit (key 0123456789ab); restored", nil)
	if len(frames) != 1 || frames[0].Event != "cache" || frames[0].Level != "info" || frames[0].Message != "cache npm: hit (key 0123456789ab); restored" {
		t.Fatalf("job log frames = %+v", frames)
	}
	if len(annotations) != 1 || annotations[0].Level != "info" || annotations[0].Message != frames[0].Message {
		t.Fatalf("annotations = %+v", annotations)
	}
}

func TestCacheFailureCauseReachesOnlyTheHostLog(t *testing.T) {
	const cause = "refused at /srv/private with token hunter2"
	for _, tc := range []struct {
		name, line string
		breakCache func(*DepcacheRecords, *depcacheBackendFixture, *nodewire.JobSpec)
	}{
		{"prepare", "preparation failed", func(adapter *DepcacheRecords, _ *depcacheBackendFixture, job *nodewire.JobSpec) {
			job.Caches[0].Path, job.Caches[0].Resolver = "", "resolver"
			adapter.Resolve = func(context.Context, NodeInput, nodewire.CacheSpec) (string, error) { return "", errors.New(cause) }
		}},
		{"restore", "restore failed", func(_ *DepcacheRecords, backend *depcacheBackendFixture, _ *nodewire.JobSpec) {
			backend.onLookupDepcache = func(context.Context, blob.DepcacheLookup) (blob.DepcacheHit, error) {
				return blob.DepcacheHit{}, errors.New(cause)
			}
		}},
		{"save", "save failed", func(adapter *DepcacheRecords, _ *depcacheBackendFixture, _ *nodewire.JobSpec) {
			adapter.Bind = func(context.Context, NodeInput, blob.DepcacheKey) (JobUpload, error) {
				return JobUpload{}, errors.New(cause)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hostLog := captureHostLog(t)
			input, adapter, backend, job := depcacheFixture(t)
			tc.breakCache(&adapter, backend, &job)
			var shown []string
			h := &nodeExecutor{deps: ExecutorDependencies{
				Masker:        testMasker("hunter2"),
				PrepareCaches: adapter.Prepare,
				Log: func(_ context.Context, _ NodeInput, frame nodewire.FrameLog) error {
					shown = append(shown, frame.Message+string(frame.Attrs))
					return nil
				},
				Annotate: func(_ context.Context, _ NodeInput, body nodewire.AnnotationRequest) error {
					shown = append(shown, body.Annotation.Message)
					return nil
				},
			}}
			if _, err := h.layers(t.Context(), &input, job, func() (runstate.NodeResult, error) {
				writeVendor(t, input.Entry.Directory)
				return runstate.NodeResult{Outcome: runstate.NodeSuccess}, nil
			}); err != nil {
				t.Fatal(err)
			}
			if len(shown) != 2 || !strings.Contains(shown[0], tc.line) || strings.Contains(strings.Join(shown, ""), "refused at") {
				t.Errorf("user lines = %q, want %q without its cause", shown, tc.line)
			}
			if got := hostLog.String(); !strings.Contains(got, "refused at /srv/private") || strings.Contains(got, "hunter2") {
				t.Errorf("host log = %q, want the masked cause", got)
			}
		})
	}
}

func captureHostLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var log bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &log
}

func TestCacheReporterUsesTheFinishingAttempt(t *testing.T) {
	input, adapter, _, job := depcacheFixture(t)
	input.Attempt = 1
	var logged, annotated []runspec.AttemptOrdinal
	h := &nodeExecutor{deps: ExecutorDependencies{
		PrepareCaches: adapter.Prepare,
		Log: func(_ context.Context, in NodeInput, frame nodewire.FrameLog) error {
			if frame.Event == "cache" {
				logged = append(logged, in.Attempt)
			}
			return nil
		},
		Annotate: func(_ context.Context, in NodeInput, _ nodewire.AnnotationRequest) error {
			annotated = append(annotated, in.Attempt)
			return nil
		},
	}}
	if _, err := h.layers(t.Context(), &input, job, func() (runstate.NodeResult, error) {
		input.Attempt = 2
		writeVendor(t, input.Entry.Directory)
		return runstate.NodeResult{Outcome: runstate.NodeSuccess}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(logged) != 1 || logged[0] != 2 || len(annotated) != 1 || annotated[0] != 2 {
		t.Fatalf("cache outcome logged by attempts %v and annotated by %v, want attempt 2 once", logged, annotated)
	}
}

func TestDepcacheIgnoresDirectoriesSavedBeforePartialRunsWereExcluded(t *testing.T) {
	input, adapter, backend, job := depcacheFixture(t)
	seedDepcache(t, input, adapter, backend, job)
	old, err := directoryCacheKey(t.Context(), input.Entry.Directory, job.Caches[0])
	if err != nil {
		t.Fatal(err)
	}
	current := blob.Record{Key: backend.commit.Key, Digest: backend.commit.Digest}
	saved := current
	saved.Key.Scope.Key = old
	backend.onLookupDepcache = func(_ context.Context, lookup blob.DepcacheLookup) (blob.DepcacheHit, error) {
		return blob.DepcacheHit{Found: lookup.Key.Key == saved.Key.Scope.Key, Record: saved}, nil
	}
	restored := func() bool {
		t.Helper()
		if err := os.RemoveAll(filepath.Join(input.Entry.Directory, "vendor")); err != nil {
			t.Fatal(err)
		}
		if _, err := adapter.Prepare(t.Context(), input, job, nil); err != nil {
			t.Fatal(err)
		}
		_, err := os.Stat(filepath.Join(input.Entry.Directory, "vendor/module/file"))
		return err == nil
	}
	if restored() {
		t.Fatal("restored a directory a partial run may have saved")
	}
	saved = current
	if !restored() {
		t.Fatal("did not restore a directory saved now")
	}
}
