package localcontroller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
)

func cleanupController(t *testing.T) (*localController, Binding) {
	t.Helper()
	var binding Binding
	c := openFixture(t, func(_ context.Context, b Binding) (Services, error) {
		binding = b
		return serviceFixture(b), nil
	})
	return c, binding
}

func seedCheckoutRun(t *testing.T, b Binding, id string, finished time.Duration, files ...string) string {
	t.Helper()
	seedOwner(t, b, id, true)
	if finished > 0 {
		if _, err := stateSQL(t, b).ExecContext(t.Context(), `UPDATE runs SET status='failed',finished_at=? WHERE id=?`, time.Now().Add(-finished).UnixNano(), id); err != nil {
			t.Fatal(err)
		}
	}
	return writeRunFiles(t, b, id, files...)
}

func writeRunFiles(t *testing.T, b Binding, id string, files ...string) string {
	t.Helper()
	dir := filepath.Join(b.Home, "runs", id)
	for _, name := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("12345"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func remainingFiles(t *testing.T, dir string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			relative, _ := filepath.Rel(dir, path)
			files = append(files, filepath.ToSlash(relative))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

var checkoutFiles = []string{"committed-source/checkout/a", "pipeline-source/checkout/b", "revision-123/c", "revision-committed-source/d", "logs/job.log"}

func TestFinishedRunCheckoutsAreRemoved(t *testing.T) {
	const live = "live"
	for _, tc := range []struct {
		name     string
		finished time.Duration
		noRecord bool
		removed  bool
	}{
		{name: "finished", finished: 61 * time.Minute, removed: true},
		{name: "just-finished", finished: 59 * time.Minute},
		{name: "unfinished"},
		{name: live, finished: 61 * time.Minute},
		{name: "no-record", noRecord: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, b := cleanupController(t)
			var dir string
			if tc.noRecord {
				dir = writeRunFiles(t, b, tc.name, checkoutFiles...)
			} else {
				dir = seedCheckoutRun(t, b, tc.name, tc.finished, checkoutFiles...)
			}
			c.cleanCheckouts(t.Context(), func(run string) bool { return run == live })
			want := checkoutFiles
			if tc.removed {
				want = []string{"logs/job.log"}
			}
			if got := remainingFiles(t, dir); !slices.Equal(got, slices.Sorted(slices.Values(want))) {
				t.Errorf("run directory holds %q, want %q", got, want)
			}
		})
	}
}

func TestCheckoutCleanupFollowsNoLinksOutOfTheRun(t *testing.T) {
	c, b := cleanupController(t)
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.MkdirAll(filepath.Join(outside, "committed-source"), 0o700); err != nil {
		t.Fatal(err)
	}
	dir := seedCheckoutRun(t, b, "links", 2*time.Hour, "logs/job.log")
	seedCheckoutRun(t, b, "linked", 2*time.Hour)
	for link, target := range map[string]string{filepath.Join(dir, "committed-source"): outside, filepath.Join(b.Home, "runs", "linked"): outside} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	c.cleanCheckouts(t.Context(), func(string) bool { return false })
	if _, err := os.Lstat(filepath.Join(dir, "committed-source")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the link in the run directory remains: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "committed-source")); err != nil {
		t.Errorf("cleanup reached outside the runs directory: %v", err)
	}
}

func TestOneUnreadableRunDoesNotStopCheckoutCleanup(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs file permissions that bind this user")
	}
	c, b := cleanupController(t)
	unreadable := seedCheckoutRun(t, b, "a-unreadable", 2*time.Hour, "committed-source/a")
	readable := seedCheckoutRun(t, b, "b-readable", 2*time.Hour, "committed-source/a")
	if err := os.Chmod(unreadable, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(unreadable, 0o700); err != nil {
			t.Error(err)
		}
	})
	removed, failures, err := c.removeFinishedCheckouts(t.Context(), func(string) bool { return false })
	if removed != 1 || failures != 1 || !errors.Is(err, fs.ErrPermission) {
		t.Errorf("removed %d with %d failures and error %v, want one of each and a permission error", removed, failures, err)
	}
	if got := remainingFiles(t, readable); len(got) != 0 {
		t.Errorf("the readable run still holds %q", got)
	}
}

func TestAReadOnlyCheckoutIsRemovedInOnePass(t *testing.T) {
	c, b := cleanupController(t)
	dir := seedCheckoutRun(t, b, "read-only", 2*time.Hour, "committed-source/mod/pkg/a", "pipeline-source/b", "revision-committed-source/c")
	for _, name := range []string{"committed-source/mod/pkg", "committed-source/mod", "committed-source"} {
		if err := os.Chmod(filepath.Join(dir, name), 0o500); err != nil {
			t.Fatal(err)
		}
	}
	removed, failures, err := c.removeFinishedCheckouts(t.Context(), func(string) bool { return false })
	if removed != 1 || failures != 0 || err != nil {
		t.Errorf("removed %d with %d failures: %v", removed, failures, err)
	}
	if got := remainingFiles(t, dir); len(got) != 0 {
		t.Errorf("run directory holds %q", got)
	}
}

func recordSource(t *testing.T, b Binding, id, checkout string) {
	t.Helper()
	request, err := json.Marshal(map[string]any{"version": 1, "request": runspec.Request{Source: runspec.Source{Location: runspec.SourceLocation{LocalCheckout: checkout}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stateSQL(t, b).ExecContext(t.Context(), `UPDATE runs SET request_json=? WHERE id=?`, request, id); err != nil {
		t.Fatal(err)
	}
}

func TestACheckoutStaysHoweverItsPathWasRecorded(t *testing.T) {
	c, b := cleanupController(t)
	outer := seedCheckoutRun(t, b, "outer", 2*time.Hour, "committed-source/checkout/nested/a")
	seedCheckoutRun(t, b, "inner", 0)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(filepath.Join(outer, "committed-source", "checkout"), link); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{
		"link":         filepath.Join(link, "nested"),
		"another case": filepath.Join(b.Home, "RUNS", "outer", "committed-source", "checkout"),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := os.Stat(path); err != nil {
				t.Skipf("this filesystem distinguishes case: %v", err)
			}
			recordSource(t, b, "inner", path)
			c.cleanCheckouts(t.Context(), func(string) bool { return false })
			if got := remainingFiles(t, outer); len(got) != 1 {
				t.Errorf("run directory holds %q, want its checkout", got)
			}
		})
	}
}

func TestAnUnreadableRequestKeepsEveryCheckoutAndIsNamed(t *testing.T) {
	c, b := cleanupController(t)
	dir := seedCheckoutRun(t, b, "outer", 2*time.Hour, "committed-source/a")
	seedCheckoutRun(t, b, "damaged", 0)
	if _, err := stateSQL(t, b).ExecContext(t.Context(), `UPDATE runs SET request_json=? WHERE id='damaged'`, []byte("{")); err != nil {
		t.Fatal(err)
	}
	removed, _, err := c.removeFinishedCheckouts(t.Context(), func(string) bool { return false })
	if got := remainingFiles(t, dir); removed != 0 || len(got) != 1 {
		t.Errorf("removed %d runs and left %q", removed, got)
	}
	if err == nil || !strings.Contains(err.Error(), "keep every checkout") || !strings.Contains(err.Error(), "run damaged") {
		t.Errorf("error %v does not say that run damaged stops cleanup", err)
	}
}

func TestARunStartedDuringCleanupKeepsItsSource(t *testing.T) {
	c, b := cleanupController(t)
	seedCheckoutRun(t, b, "a", 2*time.Hour, "committed-source/a")
	second := seedCheckoutRun(t, b, "b", 2*time.Hour, "committed-source/a")
	removed, failures, err := c.removeFinishedCheckouts(t.Context(), func(run string) bool {
		if run == "b" {
			seedCheckoutRun(t, b, "inner", 0)
			recordSource(t, b, "inner", filepath.Join(second, "committed-source"))
		}
		return false
	})
	if got := remainingFiles(t, second); removed != 1 || failures != 0 || err != nil || len(got) != 1 {
		t.Errorf("removed %d with %d failures (%v) and left %q of the run in use", removed, failures, err, got)
	}
}

func TestACheckoutThatSuppliesAnotherRunStays(t *testing.T) {
	for _, tc := range []struct {
		name     string
		finished time.Duration
		removed  bool
	}{{name: "unfinished"}, {name: "just finished", finished: 59 * time.Minute}, {name: "finished", finished: 61 * time.Minute, removed: true}} {
		t.Run(tc.name, func(t *testing.T) {
			c, b := cleanupController(t)
			outer := seedCheckoutRun(t, b, "outer", 2*time.Hour, "committed-source/checkout/a")
			seedCheckoutRun(t, b, "inner", tc.finished)
			recordSource(t, b, "inner", filepath.Join(outer, "committed-source", "checkout"))
			link := filepath.Join(t.TempDir(), "runs")
			if err := os.Symlink(c.runsDir, link); err != nil {
				t.Fatal(err)
			}
			c.runsDir = link
			c.cleanCheckouts(t.Context(), func(run string) bool { return run == "inner" })
			if removed := len(remainingFiles(t, outer)) == 0; removed != tc.removed {
				t.Errorf("checkout removed = %t, want %t", removed, tc.removed)
			}
		})
	}
}

func TestCheckoutCleanupStopsWithTheController(t *testing.T) {
	c, b := cleanupController(t)
	seedCheckoutRun(t, b, "a", 2*time.Hour, "committed-source/a")
	second := seedCheckoutRun(t, b, "b", 2*time.Hour, "committed-source/a")
	ctx, cancel := context.WithCancel(t.Context())
	removed, _, _ := c.removeFinishedCheckouts(ctx, func(string) bool { cancel(); return false })
	if got := remainingFiles(t, second); removed != 0 || !slices.Equal(got, []string{"committed-source/a"}) {
		t.Errorf("a stopped cleanup removed %d runs and left %q of the next one", removed, got)
	}
}

func TestCheckoutCleanupRepeats(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, b := cleanupController(t)
		dir := seedCheckoutRun(t, b, "repeats", 2*time.Hour)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- c.runCheckoutCleanup(ctx, func(string) bool { return false }) }()
		synctest.Wait()
		writeRunFiles(t, b, "repeats", "committed-source/a")
		time.Sleep(checkoutCleanupInterval)
		synctest.Wait()
		if got := remainingFiles(t, dir); len(got) != 0 {
			t.Errorf("a later pass left %q", got)
		}
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	})
}

func TestCheckoutCleanupAcceptsAHomeWithoutRuns(t *testing.T) {
	c, _ := cleanupController(t)
	if removed, failures, err := c.removeFinishedCheckouts(t.Context(), func(string) bool { return false }); removed != 0 || failures != 0 || err != nil {
		t.Errorf("removed %d with %d failures: %v", removed, failures, err)
	}
}

func TestCheckoutCleanupRemovesALimitedNumberOfRunsAndLogsThem(t *testing.T) {
	c, b := cleanupController(t)
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	for i := range checkoutCleanupBatch + 1 {
		seedCheckoutRun(t, b, "run-"+strings.Repeat("x", i+1), 2*time.Hour, "committed-source/a")
	}
	left := func() int {
		matches, err := filepath.Glob(filepath.Join(b.Home, "runs", "*", "committed-source"))
		if err != nil {
			t.Fatal(err)
		}
		return len(matches)
	}
	for pass, want := range []struct {
		left int
		log  string
	}{{1, "runs=100"}, {0, "runs=1"}, {0, ""}} {
		logs.Reset()
		c.cleanCheckouts(t.Context(), func(string) bool { return false })
		if got := left(); got != want.left {
			t.Errorf("pass %d left %d checkouts, want %d", pass, got, want.left)
		}
		if got := logs.String(); !strings.Contains(got, want.log) || (want.log == "") != (got == "") || strings.Count(got, "\n") > 1 {
			t.Errorf("pass %d logged %q, want one line with %q", pass, got, want.log)
		}
	}
}

func TestBlockedCheckoutCleanupDoesNotStallMaintenance(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var completions atomic.Int32
		var binding Binding
		c := openFixture(t, func(_ context.Context, b Binding) (Services, error) {
			binding = b
			services := serviceFixture(b)
			services.Complete = func(context.Context) error {
				completions.Add(1)
				return nil
			}
			return services, nil
		})
		if _, err := c.Reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		writeRunFiles(t, binding, "blocked", "committed-source/a")
		if _, err := stateSQL(t, binding).ExecContext(t.Context(), `INSERT INTO runs(team,id,number,pipeline,status,finished_at,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,log_retention_class,log_retention_days)
VALUES (?,'blocked',1,'pipeline','success',1,?,'request',1,'gh:1','host','execute','account',1,'r30',30)`, binding.Tenant.Team(), []byte(`{"version":1,"request":{"origin":"local"},"provenance":{"trust":"asserted","pipeline":"pipeline","writer":"account/fixture"}}`)); err != nil {
			t.Fatal(err)
		}
		cleaning, release := make(chan struct{}), make(chan struct{})
		ctx, cancel := context.WithCancel(t.Context())
		joined := make(chan error, 1)
		go func() {
			joined <- c.Run(ctx, wingd.LocalReports{Activity: func(wingd.LocalActivity) error { return nil }, Runner: func(error) {}, HoldsRun: func(string) bool {
				close(cleaning)
				<-release
				return false
			}})
		}()
		synctest.Wait()
		select {
		case <-cleaning:
		default:
			close(release)
			cancel()
			t.Fatalf("cleanup removed a checkout without asking for its tickets: %v", <-joined)
		}
		time.Sleep(5 * time.Second)
		synctest.Wait()
		if n := completions.Load(); n < 5 {
			t.Errorf("maintenance ran %d times in 5s while cleanup was blocked", n)
		}
		close(release)
		synctest.Wait()
		if _, err := os.Stat(filepath.Join(binding.Home, "runs", "blocked", "committed-source")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the checkout remains after cleanup resumed: %v", err)
		}
		cancel()
		if err := <-joined; err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	})
}

func TestCheckoutsStayWithoutTheDaemonsAdmissionRecords(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, b := cleanupController(t)
		if _, err := c.Reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		dir := seedCheckoutRun(t, b, "finished", 2*time.Hour, "committed-source/a")
		ctx, cancel := context.WithCancel(t.Context())
		joined := make(chan error, 1)
		go func() {
			joined <- c.Run(ctx, wingd.LocalReports{Activity: func(wingd.LocalActivity) error { return nil }, Runner: func(error) {}})
		}()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if got := remainingFiles(t, dir); len(got) != 1 {
			t.Errorf("run directory holds %q, want its checkout", got)
		}
		cancel()
		if err := <-joined; err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	})
}
