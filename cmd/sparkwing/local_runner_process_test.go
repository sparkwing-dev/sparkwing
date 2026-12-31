package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/crontimer"
	"github.com/sparkwing-dev/sparkwing/internal/engine"

	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

type runnerDiscoveryFixture struct {
	active localhostwire.LocalRunnerInstance
	read   func(string) (localhostwire.LocalRunnerInstance, error)
}

func (f runnerDiscoveryFixture) Active(context.Context) (localhostwire.LocalRunnerInstance, error) {
	if f.active.ID == "" {
		return f.active, &apierr.Error{Code: apierr.NotFound}
	}
	return f.active, nil
}

func (f runnerDiscoveryFixture) Read(_ context.Context, id string) (localhostwire.LocalRunnerInstance, error) {
	return f.read(id)
}

func TestLocalRunnerSupervisorReusesOnlyMatchingLiveBuild(t *testing.T) {
	for _, change := range []string{"same", "version", "build", "dead", "absent", "unknown"} {
		t.Run(change, func(t *testing.T) {
			old := localhostwire.LocalRunnerInstance{ID: "old", State: "active", Version: "v1", BuildIdentity: "build"}
			fixture := runnerDiscoveryFixture{active: old}
			supervisor := localRunnerProcessSupervisor{
				version: "v1", build: "build",
				alive: func(instance localhostwire.LocalRunnerInstance) (bool, error) {
					if change == "unknown" {
						return false, os.ErrPermission
					}
					return change != "dead" || instance.ID != "old", nil
				},
			}
			switch change {
			case "version":
				fixture.active.Version = "v0"
			case "build":
				fixture.active.BuildIdentity = "old-build"
			case "absent":
				fixture.active.ID = ""
			}
			var started string
			supervisor.start = func(_ context.Context, id string, _ wingd.RunnerLimits) error { started = id; return nil }
			fixture.read = func(id string) (localhostwire.LocalRunnerInstance, error) {
				if id != started || id == old.ID {
					t.Fatalf("startup read changed instance: %s", id)
				}
				return localhostwire.LocalRunnerInstance{ID: id, State: "active", Version: "v1", BuildIdentity: "build"}, nil
			}
			supervisor.registry = fixture
			_, err := supervisor.ensure(t.Context())
			if change == "unknown" {
				if !errors.Is(err, os.ErrPermission) || started != "" {
					t.Fatalf("unknown process triggered replacement: %s %v", started, err)
				}
				return
			}
			if err != nil || (started == "") != (change == "same") {
				t.Fatalf("reuse %s: started=%s err=%v", change, started, err)
			}
		})
	}
}

func TestLocalRunnerSupervisorDoesNotRetireOldRunnerOnFailedStartup(t *testing.T) {
	failure := errors.New("manager unavailable")
	supervisor := localRunnerProcessSupervisor{
		registry: runnerDiscoveryFixture{active: localhostwire.LocalRunnerInstance{ID: "old", BuildIdentity: "old-build"}},
		version:  "v1", build: "build", alive: func(localhostwire.LocalRunnerInstance) (bool, error) { return true, nil },
		start: func(context.Context, string, wingd.RunnerLimits) error { return failure },
	}
	if serving, err := supervisor.ensure(t.Context()); !errors.Is(err, failure) || !serving {
		t.Fatalf("startup failure: serving=%t err=%v", serving, err)
	}
}

func TestLocalRunnerSupervisorRejectsChangedReadyIdentity(t *testing.T) {
	supervisor := localRunnerProcessSupervisor{
		registry: runnerDiscoveryFixture{read: func(id string) (localhostwire.LocalRunnerInstance, error) {
			return localhostwire.LocalRunnerInstance{ID: id, Version: "v1", BuildIdentity: "other", State: "active"}, nil
		}},
		version: "v1", build: "build", alive: func(localhostwire.LocalRunnerInstance) (bool, error) { return true, nil },
		start: func(context.Context, string, wingd.RunnerLimits) error { return nil },
	}
	if _, err := supervisor.ensure(t.Context()); err == nil {
		t.Fatal("accepted a different executable")
	}
}

func TestPinnedLocalRunnerExecutableSurvivesInstallAndRejectsCorruption(t *testing.T) {
	home := t.TempDir()
	source := filepath.Join(home, "installed")
	if err := os.WriteFile(source, []byte("first"), 0o700); err != nil {
		t.Fatal(err)
	}
	first, build, err := engine.RetainExecutable(filepath.Join(home, "runners", "builds"), source, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source, []byte("next"), 0o700); err != nil {
		t.Fatal(err)
	}
	next, nextBuild, err := engine.RetainExecutable(filepath.Join(home, "runners", "builds"), source, "")
	if err != nil || first == next || build == nextBuild {
		t.Fatalf("install did not preserve builds: %s %s %v", first, next, err)
	}
	data, err := os.ReadFile(first)
	if err != nil || string(data) != "first" {
		t.Fatalf("old image changed: %q %v", data, err)
	}
	if err := os.WriteFile(next, []byte("corrupt"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := engine.RetainExecutable(filepath.Join(home, "runners", "builds"), source, ""); err == nil {
		t.Fatal("reused corrupt image")
	}
}

func TestPinnedLocalRunnerExecutableReusesOnlyIdenticalBytes(t *testing.T) {
	for _, change := range []string{"unchanged", "same-size", "shorter", "longer"} {
		t.Run(change, func(t *testing.T) {
			home := t.TempDir()
			source := filepath.Join(home, "installed")
			original := strings.Repeat("first", 20000)
			if err := os.WriteFile(source, []byte(original), 0o700); err != nil {
				t.Fatal(err)
			}
			path, build, err := engine.RetainExecutable(filepath.Join(home, "runners", "builds"), source, "")
			if err != nil {
				t.Fatal(err)
			}
			contents := original
			switch change {
			case "same-size":
				contents = original[:len(original)-1] + "x"
			case "shorter":
				contents = original[:len(original)-1]
			case "longer":
				contents = original + "x"
			}
			if err := os.WriteFile(path, []byte(contents), 0o700); err != nil {
				t.Fatal(err)
			}
			next, nextBuild, err := engine.RetainExecutable(filepath.Join(home, "runners", "builds"), source, "")
			if change == "unchanged" {
				if err != nil || path != next || build != nextBuild {
					t.Fatalf("reuse = %s %s %v", next, nextBuild, err)
				}
			} else {
				if err == nil {
					t.Fatal("reused changed executable")
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				next, nextBuild, err := engine.RetainExecutable(filepath.Join(home, "runners", "builds"), source, build)
				if err != nil || next != path || nextBuild != build {
					t.Fatalf("restore missing image = %s %s %v", next, nextBuild, err)
				}
			}
			files, err := os.ReadDir(filepath.Dir(path))
			if err != nil {
				t.Fatal(err)
			}
			if len(files) != 1 {
				t.Fatalf("staged files survived: %v", files)
			}
		})
	}
}

func TestPinnedLocalRunnerReusesAcceptedImageWithoutDirectoryWrites(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows directory modes do not remove write access")
	}
	home := t.TempDir()
	source := filepath.Join(home, "installed")
	if err := os.WriteFile(source, []byte("accepted"), 0o700); err != nil {
		t.Fatal(err)
	}
	first, build, err := engine.RetainExecutable(filepath.Join(home, "runners", "builds"), source, "")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(first)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	next, nextBuild, err := engine.RetainExecutable(filepath.Join(home, "runners", "builds"), source, build)
	if err != nil || next != first || nextBuild != build {
		t.Fatalf("reuse without staging = %s %s %v", next, nextBuild, err)
	}
}

func TestPinnedLocalRunnerRefusesChangedAcceptedSource(t *testing.T) {
	for _, retained := range []bool{false, true} {
		t.Run(fmt.Sprintf("retained=%t", retained), func(t *testing.T) {
			home := t.TempDir()
			source := filepath.Join(home, "installed")
			contents := []byte("accepted")
			sum := sha256.Sum256(contents)
			build := hex.EncodeToString(sum[:])
			if err := os.WriteFile(source, contents, 0o700); err != nil {
				t.Fatal(err)
			}
			if retained {
				path, _, err := engine.RetainExecutable(filepath.Join(home, "runners", "builds"), source, build)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("replaced"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			replacement := filepath.Join(home, "replacement")
			if err := os.WriteFile(replacement, []byte("replaced"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(replacement, source); err != nil {
				t.Fatal(err)
			}
			if _, _, err := engine.RetainExecutable(filepath.Join(home, "runners", "builds"), source, build); err == nil {
				t.Fatal("accepted source replacement")
			}
			files, err := os.ReadDir(filepath.Join(home, "runners", "builds"))
			if err != nil || len(files) != map[bool]int{false: 0, true: 1}[retained] {
				t.Fatalf("unexpected retained/staged files: %v %v", files, err)
			}
		})
	}
}

func TestLocalRunnerSupervisorBoundsActivationWithoutKillingProcess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := 0
		supervisor := localRunnerProcessSupervisor{
			registry: runnerDiscoveryFixture{read: func(string) (localhostwire.LocalRunnerInstance, error) {
				return localhostwire.LocalRunnerInstance{}, &apierr.Error{Code: apierr.NotFound}
			}},
			version: "v1", build: "build", alive: func(localhostwire.LocalRunnerInstance) (bool, error) { return true, nil },
			start: func(context.Context, string, wingd.RunnerLimits) error { started++; return nil },
		}
		start := time.Now()
		if _, err := supervisor.ensure(t.Context()); !errors.Is(err, context.DeadlineExceeded) || started != 1 || time.Since(start) != 45*time.Second {
			t.Fatalf("activation deadline: starts=%d elapsed=%s err=%v", started, time.Since(start), err)
		}
	})
}

func TestLocalRunnerSupervisorBacksOffFailedStartupWithoutStoppingController(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		starts := 0
		var reports []error
		failure := errors.New("launchd domain unavailable")
		supervisor := localRunnerProcessSupervisor{
			registry: runnerDiscoveryFixture{}, version: "v1", build: "build",
			alive:  func(localhostwire.LocalRunnerInstance) (bool, error) { return true, nil },
			start:  func(context.Context, string, wingd.RunnerLimits) error { starts++; return failure },
			report: func(err error) { reports = append(reports, err) },
		}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
		defer cancel()
		if err := supervisor.run(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("supervisor stopped before its controller: %v", err)
		}
		if starts != 7 {
			t.Fatalf("startup attempts = %d, want 7 (0, 2, 6, 14, 30, 62, 122s)", starts)
		}
		if len(reports) != starts {
			t.Fatalf("reported %d of %d failed starts", len(reports), starts)
		}
		for _, report := range reports {
			if !errors.Is(report, failure) {
				t.Fatalf("failed start reported %v, want %v", report, failure)
			}
		}
	})
}

func TestLocalRunnerSupervisorReportsRecoveryAndServingPredecessor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		failure := errors.New("manager unavailable")
		// safety: time.Sleep gives no happens-before edge to the supervisor goroutine it wakes,
		// so state shared with the start and report hooks needs its own lock.
		var mu sync.Mutex
		fails := true
		var reports []error
		setFails := func(v bool) { mu.Lock(); defer mu.Unlock(); fails = v }
		snapshot := func() []error { mu.Lock(); defer mu.Unlock(); return append([]error(nil), reports...) }
		active := localhostwire.LocalRunnerInstance{}
		supervisor := localRunnerProcessSupervisor{
			version: "v1", build: "build",
			alive: func(localhostwire.LocalRunnerInstance) (bool, error) { return true, nil },
			start: func(context.Context, string, wingd.RunnerLimits) error {
				mu.Lock()
				defer mu.Unlock()
				if fails {
					return failure
				}
				return nil
			},
			report: func(err error) { mu.Lock(); defer mu.Unlock(); reports = append(reports, err) },
		}
		supervisor.registry = runnerDiscoveryFixture{active: active, read: func(id string) (localhostwire.LocalRunnerInstance, error) {
			return localhostwire.LocalRunnerInstance{ID: id, State: "active", Version: "v1", BuildIdentity: "build"}, nil
		}}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- supervisor.run(ctx) }()
		synctest.Wait()
		if got := snapshot(); len(got) != 1 || !errors.Is(got[0], failure) {
			t.Fatalf("first failed start reported %v", got)
		}
		setFails(false)
		time.Sleep(localRunnerMaxRetry)
		synctest.Wait()
		if got := snapshot(); len(got) < 2 || got[len(got)-1] != nil {
			t.Fatalf("recovered start reported %v", got)
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}

		setFails(true)
		supervisor.registry = runnerDiscoveryFixture{active: localhostwire.LocalRunnerInstance{ID: "old", Version: "v0", BuildIdentity: "old-build"}}
		if serving, err := supervisor.ensure(t.Context()); !errors.Is(err, failure) || !serving {
			t.Fatalf("outdated live runner: serving=%t err=%v", serving, err)
		}
	})
}

func TestLocalRunnerFailedReplacementLogSaysWhichRunnerServes(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		active     localhostwire.LocalRunnerInstance
	}{
		{"no runner", "local runner unavailable; queued jobs wait until it starts", localhostwire.LocalRunnerInstance{}},
		{"older runner", "could not replace the local runner; the previous runner keeps running jobs", localhostwire.LocalRunnerInstance{ID: "old", Version: "v0", BuildIdentity: "old-build"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logged bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })
			synctest.Test(t, func(t *testing.T) {
				supervisor := localRunnerProcessSupervisor{
					registry: runnerDiscoveryFixture{active: tc.active}, version: "v1", build: "build",
					alive:  func(localhostwire.LocalRunnerInstance) (bool, error) { return true, nil },
					start:  func(context.Context, string, wingd.RunnerLimits) error { return errors.New("manager unavailable") },
					report: func(error) {},
				}
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				if err := supervisor.run(ctx); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatal(err)
				}
			})
			if want := fmt.Sprintf("msg=%q", tc.want); strings.Count(logged.String(), "msg=") != 1 || !strings.Contains(logged.String(), want) {
				t.Fatalf("log = %q, want only %s", &logged, want)
			}
		})
	}
}

func TestLocalRunnerSupervisorRollsRunnerStartedUnderAnotherBudget(t *testing.T) {
	want := wingd.RunnerLimits{CPUCores: 1, Nice: 10}
	for _, tc := range []struct {
		name     string
		applied  wingd.RunnerLimits
		readable bool
		ours     bool
		restart  bool
	}{
		{"same limits", want, true, false, false},
		{"older budget", wingd.RunnerLimits{CPUCores: 2, Nice: 10}, true, false, true},
		{"no limits", wingd.RunnerLimits{}, true, false, true},
		{"unreadable", wingd.RunnerLimits{}, false, false, false},
		{"granted less than asked", wingd.RunnerLimits{}, true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := localhostwire.LocalRunnerInstance{ID: "old", PID: 41, State: "active", Version: "v1", BuildIdentity: "build"}
			var started string
			supervisor := localRunnerProcessSupervisor{
				version: "v1", build: "build", limits: func(context.Context) (wingd.RunnerLimits, error) { return want, nil }, started: map[string]bool{},
				alive: func(localhostwire.LocalRunnerInstance) (bool, error) { return true, nil },
				applied: func(instance localhostwire.LocalRunnerInstance) (wingd.RunnerLimits, bool) {
					if instance.PID != 41 {
						t.Fatalf("read back limits of %+v", instance)
					}
					return tc.applied, tc.readable
				},
				start: func(_ context.Context, id string, _ wingd.RunnerLimits) error { started = id; return nil },
			}
			if tc.ours {
				supervisor.started[old.ID] = true
			}
			supervisor.registry = runnerDiscoveryFixture{active: old, read: func(id string) (localhostwire.LocalRunnerInstance, error) {
				return localhostwire.LocalRunnerInstance{ID: id, State: "active", Version: "v1", BuildIdentity: "build"}, nil
			}}
			serving, err := supervisor.ensure(t.Context())
			if err != nil || !serving || (started != "") != tc.restart {
				t.Fatalf("serving=%v started=%q err=%v; want restart=%v", serving, started, err, tc.restart)
			}
			if tc.restart && !supervisor.started[started] {
				t.Fatal("the successor was not recorded as started under the current limits")
			}
		})
	}
}

func TestLocalRunnerSupervisorRequiresTheLaunchGuard(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	home := t.TempDir()
	t.Setenv("SPARKWING_HOME", home)
	err := superviseLocalRunnerProcess(t.Context(), crontimer.Host{SparkwingHome: home}, wingd.LocalReports{}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "launch guard") {
		t.Fatalf("runner supervisor without launch guard = %v", err)
	}
}

func TestLocalRunnerSupervisorPublishesAbsenceBeforeRestart(t *testing.T) {
	observations := make(chan string, 1)
	observations <- "stale-runner"
	restart := errors.New("fixture restart")
	supervisor := localRunnerProcessSupervisor{
		observations: observations,
		registry:     runnerDiscoveryFixture{},
		start: func(context.Context, string, wingd.RunnerLimits) error {
			select {
			case id := <-observations:
				if id != "" {
					t.Errorf("runner observation during restart: %q", id)
				}
			default:
				t.Error("restart began before absence was reported")
			}
			return restart
		},
	}
	if serving, err := supervisor.ensure(t.Context()); serving || !errors.Is(err, restart) {
		t.Fatalf("serving=%t, err=%v", serving, err)
	}
}

func TestLocalRunnerDoesNotStartWithoutTheLimitsItCannotRead(t *testing.T) {
	config := filepath.Join(t.TempDir(), "config.yaml")
	t.Setenv("SPARKWING_CONFIG", config)
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(config, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("admission:\n  budget: unreadable\n")
	limits := localRunnerLimits()
	for name, active := range map[string]localhostwire.LocalRunnerInstance{
		"no runner":   {},
		"live runner": {ID: "old", Version: "v1", BuildIdentity: "build"},
	} {
		supervisor := localRunnerProcessSupervisor{
			registry: runnerDiscoveryFixture{active: active}, version: "v1", build: "build", limits: limits,
			alive:   func(localhostwire.LocalRunnerInstance) (bool, error) { return true, nil },
			applied: func(localhostwire.LocalRunnerInstance) (wingd.RunnerLimits, bool) { return wingd.RunnerLimits{}, true },
			start: func(context.Context, string, wingd.RunnerLimits) error {
				t.Errorf("%s: a runner started without its limits", name)
				return errors.New("started")
			},
		}
		serving, err := supervisor.ensure(t.Context())
		if serving != (active.ID != "") || err == nil || !strings.Contains(err.Error(), "admission.budget") {
			t.Errorf("%s: serving=%t err=%v, want the unreadable budget as the cause", name, serving, err)
		}
	}
	write("admission:\n  budget: 0.5,enforce\n")
	first, err := limits(t.Context())
	if err != nil || first.CPUCores != 0.5 {
		t.Fatalf("limits after the budget is repaired = %+v, %v", first, err)
	}
	write("admission:\n  budget: 0.25,enforce\n")
	if again, err := limits(t.Context()); err != nil || again != first {
		t.Fatalf("limits changed to %+v, %v before the controller restarted", again, err)
	}
}
