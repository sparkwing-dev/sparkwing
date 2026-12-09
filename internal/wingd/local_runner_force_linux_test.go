package wingd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/crontimer"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/paths"
	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
	"github.com/sparkwing-dev/sparkwing/internal/sessionledger"
	"github.com/sparkwing-dev/sparkwing/internal/wingd/journal"
	"github.com/sparkwing-dev/sparkwing/sparkwing/testsupport/testhome"
)

func TestForcedControllerStopEndsTheRunnerSession(t *testing.T) {
	for _, gracefulFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("graceful_first=%t", gracefulFirst), func(t *testing.T) {
			testhome.Set(t, testhome.TempDir(t))
			d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
			t.Setenv("SPARKWING_HOME", d.layout.home)

			job := startAdmissionOrphan(t)
			registerAdmissionOrphan(t, d, job)
			step := startAdmissionOrphan(t)
			cliStep := startAdmissionOrphan(t)
			birth, err := admissionProcessBirth(job.holder)
			if err != nil {
				t.Fatal(err)
			}
			cliBirth, err := admissionProcessBirth(os.Getpid())
			if err != nil {
				t.Fatal(err)
			}
			ledger := sessionledger.Open(paths.PathsAt(d.layout.home).SessionLedgerDir())
			for _, rec := range []sessionledger.Record{
				{
					Run: "runner-run", Node: "job", OwnerPID: job.holder, OwnerBirth: birth,
					Handle: sessionledger.Handle{Kind: "session", LeaderPID: step.root, SessionID: step.root, LeaderBirth: step.birth},
				},
				{
					Run: "cli-run", Node: "job", OwnerPID: os.Getpid(), OwnerBirth: cliBirth,
					Handle: sessionledger.Handle{Kind: "session", LeaderPID: cliStep.root, SessionID: cliStep.root, LeaderBirth: cliStep.birth},
				},
			} {
				release, err := ledger.Record(rec)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(release)
			}
			registry := &runnerHTTPFixture{instance: localhostwire.LocalRunnerInstance{
				ID: "fixture", PID: job.holder, ProcessBirth: birth, State: "active",
			}}
			d.cfg.Runs = registry
			t.Cleanup(func() { d.shutdownWithReason("fixture cleanup") })
			handler := d.controllerHTTP(http.NotFoundHandler())
			if gracefulFirst {
				first := controllerHTTPRequest(t, http.MethodPost, "drain?runner=retire", "", true)
				expired, cancel := context.WithDeadline(first.Context(), time.Time{})
				defer cancel()
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, first.WithContext(expired))
				if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "sparkwing daemon stop --force") {
					t.Fatalf("graceful stop = %d %s", w.Code, w.Body)
				}
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, controllerHTTPRequest(t, http.MethodPost, "drain-force", "", false))
			if w.Code != http.StatusUnauthorized || !processStillMatches(t, job.holder, birth) {
				t.Fatalf("unverified stop = %d %s", w.Code, w.Body)
			}
			w = httptest.NewRecorder()
			handler.ServeHTTP(w, controllerHTTPRequest(t, http.MethodPost, "drain-force", "", true))
			if w.Code != http.StatusOK {
				t.Fatalf("forced stop = %d %s", w.Code, w.Body)
			}
			if processStillMatches(t, job.holder, birth) {
				t.Fatal("forced stop acknowledged a live runner session")
			}
			for _, pid := range []int{job.root, job.child, step.root, step.child} {
				if err := admissionProcessRunning(pid); !errors.Is(err, procgroup.ErrProcessAbsent) {
					t.Errorf("force kept owned process %d alive: %v", pid, err)
				}
			}
			if !processStillMatches(t, cliStep.root, cliStep.birth) {
				t.Error("force ended a session with a live CLI owner")
			}
			select {
			case <-d.quit:
			default:
				t.Fatal("forced stop left the controller running")
			}
		})
	}
}

func processStillMatches(t *testing.T, pid int, birth string) bool {
	t.Helper()
	alive, err := LocalRunnerProcessAlive(localhostwire.LocalRunnerInstance{PID: pid, ProcessBirth: birth})
	if err != nil {
		t.Fatal(err)
	}
	return alive
}

func TestForcedControllerStopTerminatesTheHomeUnitBeforeAcknowledging(t *testing.T) {
	testhome.Set(t, testhome.TempDir(t))
	t.Setenv("SPARKWING_HOME", t.TempDir())
	synctest.Test(t, func(t *testing.T) {
		d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
		d.cfg.Runs = &runnerHTTPFixture{}
		unit := LocalRunnerServiceName(d.layout.home, "pending") + ".service"
		var kills int
		dir := filepath.Join(d.layout.home, "runners", strings.TrimSuffix(unit, ".service"))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		env := filepath.Join(dir, "runner.env")
		if err := os.WriteFile(env, []byte("HOME=/fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
		d.runnerHost = crontimer.Host{
			GOOS: "linux", SparkwingHome: d.layout.home,
			Stat: func(string) (os.FileInfo, error) { return os.Stat(d.layout.home) },
			Exec: func(_ context.Context, name string, args ...string) (string, error) {
				if name != "systemctl" {
					t.Fatalf("unexpected manager %q", name)
				}
				if slices.Equal(args, []string{"--user", "kill", "--signal=SIGKILL", unit}) {
					kills++
					if kills == 1 {
						return "Unit not found", errors.New("unit exited before kill")
					}
					if kills == 2 {
						return "Unit is not active", errors.New("no process yet")
					}
					return "", nil
				}
				if len(args) < 2 || args[1] != "list-units" {
					t.Fatalf("unexpected systemctl request %v", args)
				}
				if kills == 3 {
					return "[]", nil
				}
				return fmt.Sprintf(`[{"unit":%q}]`, unit), nil
			},
		}
		w := httptest.NewRecorder()
		request := controllerHTTPRequest(t, http.MethodPost, "drain-force", "", true)
		ctx, cancel := context.WithTimeout(request.Context(), 250*time.Millisecond)
		defer cancel()
		d.controllerHTTP(http.NotFoundHandler()).ServeHTTP(w, request.WithContext(ctx))
		if w.Code != http.StatusOK || kills != 3 {
			t.Fatalf("force stop = %d %s, kill attempts = %d", w.Code, w.Body, kills)
		}
		if _, err := os.Stat(env); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("startup environment survived force: %v", err)
		}
	})
}

func TestForcedControllerStopSkipsAnExitedLaunchdRunner(t *testing.T) {
	testhome.Set(t, testhome.TempDir(t))
	d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
	t.Setenv("SPARKWING_HOME", d.layout.home)
	d.cfg.Runs = &runnerHTTPFixture{instance: localhostwire.LocalRunnerInstance{ID: "stale", PID: os.Getpid(), ProcessBirth: "old identity"}}
	d.runnerHost = crontimer.Host{
		GOOS: "darwin", SparkwingHome: d.layout.home,
		Exec: func(context.Context, string, ...string) (string, error) {
			t.Fatal("asked launchd to kill an exited runner")
			return "", nil
		},
	}
	w := httptest.NewRecorder()
	d.controllerHTTP(http.NotFoundHandler()).ServeHTTP(w, controllerHTTPRequest(t, http.MethodPost, "drain-force", "", true))
	if w.Code != http.StatusOK {
		t.Fatalf("force stop with a stale record = %d %s", w.Code, w.Body)
	}
}

func TestCancelledForceLeavesTheControllerAvailableForAnotherStop(t *testing.T) {
	for _, retry := range []string{"drain?runner=retire", "drain", "drain-force"} {
		t.Run(retry, func(t *testing.T) {
			testhome.Set(t, testhome.TempDir(t))
			d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
			t.Setenv("SPARKWING_HOME", d.layout.home)
			d.cfg.Runs = &runnerHTTPFixture{}
			force := controllerHTTPRequest(t, http.MethodPost, "drain-force", "", true)
			ctx, cancel := context.WithCancel(force.Context())
			defer cancel()
			d.runnerHost = crontimer.Host{
				GOOS: "linux", SparkwingHome: d.layout.home,
				Stat: func(string) (os.FileInfo, error) { return os.Stat(d.layout.home) },
				Exec: func(callCtx context.Context, _ string, _ ...string) (string, error) {
					if callCtx == ctx {
						cancel()
						return "", ctx.Err()
					}
					return "[]", nil
				},
			}
			handler := d.controllerHTTP(http.NotFoundHandler())
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, force.WithContext(ctx))
			if w.Code == http.StatusOK {
				t.Fatalf("cancelled force acknowledged success: %s", w.Body)
			}
			if d.isDraining() {
				t.Error("cancelled force left the controller draining")
			}
			w = httptest.NewRecorder()
			handler.ServeHTTP(w, controllerHTTPRequest(t, http.MethodPost, retry, "", true))
			if w.Code != http.StatusOK {
				t.Fatalf("retry %s = %d %s", retry, w.Code, w.Body)
			}
			select {
			case <-d.quit:
			default:
				t.Fatal("retry acknowledged stop without shutting down")
			}
		})
	}
}

func TestForcedControllerStopBootsOutTheUserLaunchdAgent(t *testing.T) {
	testhome.Set(t, testhome.TempDir(t))
	d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
	t.Setenv("SPARKWING_HOME", d.layout.home)
	d.cfg.Runs = &runnerHTTPFixture{}
	d.launchedRunners = []localhostwire.LocalRunnerInstance{{ID: "starting"}}
	var calls []string
	d.runnerHost = crontimer.Host{
		GOOS: "darwin", SparkwingHome: d.layout.home, UID: 42,
		Exec: func(_ context.Context, name string, args ...string) (string, error) {
			if name != "launchctl" {
				t.Fatalf("unexpected manager %s", name)
			}
			target := args[len(args)-1]
			calls = append(calls, args[0]+" "+target)
			if strings.HasPrefix(target, "gui/") {
				return "Could NOT FIND DOMAIN", errors.New("headless session")
			}
			return "", nil
		},
	}
	w := httptest.NewRecorder()
	d.controllerHTTP(http.NotFoundHandler()).ServeHTTP(w, controllerHTTPRequest(t, http.MethodPost, "drain-force", "", true))
	unit := LocalRunnerServiceName(d.layout.home, "starting")
	if want := []string{"kill gui/42/" + unit, "kill user/42/" + unit, "bootout user/42/" + unit}; w.Code != http.StatusOK || !slices.Equal(calls, want) {
		t.Fatalf("force stop = %d %s, commands = %v", w.Code, w.Body, calls)
	}
}

func TestForcedControllerStopRetiresAReusedPIDWithoutSignalingItsSession(t *testing.T) {
	testhome.Set(t, testhome.TempDir(t))
	d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
	t.Setenv("SPARKWING_HOME", d.layout.home)
	unrelated := startAdmissionOrphan(t)
	registry := &runnerHTTPFixture{instance: localhostwire.LocalRunnerInstance{
		ID: "stale", PID: unrelated.root, ProcessBirth: "old identity", State: "draining",
	}}
	d.cfg.Runs = registry
	w := httptest.NewRecorder()
	d.controllerHTTP(http.NotFoundHandler()).ServeHTTP(w, controllerHTTPRequest(t, http.MethodPost, "drain-force", "", true))
	if w.Code != http.StatusOK {
		t.Errorf("force stop with a reused PID = %d %s", w.Code, w.Body)
	}
	if !processStillMatches(t, unrelated.root, unrelated.birth) || admissionProcessRunning(unrelated.child) != nil {
		t.Error("force signaled the unrelated session")
	}
	state, err := registry.ReadLocalRunner(t.Context(), "", "stale")
	if err != nil || state.State != "stopped" {
		t.Fatalf("stale row was not retired: %+v %v", state, err)
	}
}

func TestForcedControllerStopPreservesTheUserManagerFailure(t *testing.T) {
	testhome.Set(t, testhome.TempDir(t))
	d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
	t.Setenv("SPARKWING_HOME", d.layout.home)
	d.cfg.Runs = &runnerHTTPFixture{}
	d.runnerHost = crontimer.Host{
		GOOS: "linux", SparkwingHome: d.layout.home,
		Stat: func(string) (os.FileInfo, error) { return os.Stat(d.layout.home) },
		Exec: func(context.Context, string, ...string) (string, error) {
			return "Failed to connect to bus", errors.New("manager unavailable")
		},
	}
	w := httptest.NewRecorder()
	d.controllerHTTP(http.NotFoundHandler()).ServeHTTP(w, controllerHTTPRequest(t, http.MethodPost, "drain-force", "", true))
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "systemctl --user status") {
		t.Fatalf("force lost the manager error: %d %s", w.Code, w.Body)
	}
}

func TestForcedControllerStopWaitsForClosingRunnerJobs(t *testing.T) {
	testhome.Set(t, testhome.TempDir(t))
	t.Setenv("SPARKWING_HOME", t.TempDir())
	synctest.Test(t, func(t *testing.T) {
		attempts := 0
		err := waitForRunnerJobs(t.Context(), func(context.Context) error {
			attempts++
			if attempts == 1 {
				return fmt.Errorf("kill orphan job: %w", errRunnerJobClosing)
			}
			return nil
		})
		if err != nil || attempts != 2 {
			t.Fatalf("job cleanup returned %v after %d attempts", err, attempts)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := waitForRunnerJobs(ctx, func(context.Context) error { return errRunnerJobClosing }); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled cleanup = %v", err)
		}
	})
}

func TestAdmissionProcessWritesDuringGracefulAndForcedDrain(t *testing.T) {
	for _, force := range []bool{false, true} {
		t.Run(fmt.Sprint(force), func(t *testing.T) {
			testhome.Set(t, testhome.TempDir(t))
			d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
			t.Setenv("SPARKWING_HOME", d.layout.home)
			job := startAdmissionOrphan(t)
			held := registerAdmissionOrphan(t, d, job)
			writeProcess := func() int {
				return admissionHTTPCall(t, d, http.MethodPost, "/requests/"+held.ID+"/process", map[string]any{"pid": job.root, "process_birth": job.birth}).Code
			}
			if !force {
				d.markDraining()
				if status := writeProcess(); status != http.StatusOK {
					t.Fatalf("graceful drain process write = %d", status)
				}
				return
			}
			d.cfg.Runs = &runnerHTTPFixture{}
			d.runnerHost = crontimer.Host{
				GOOS: "linux", SparkwingHome: d.layout.home,
				Stat: func(string) (os.FileInfo, error) { return os.Stat(d.layout.home) },
				Exec: func(context.Context, string, ...string) (string, error) {
					if status := writeProcess(); status != http.StatusServiceUnavailable {
						t.Errorf("process write during force = %d", status)
					}
					return "[]", nil
				},
			}
			w := httptest.NewRecorder()
			d.controllerHTTP(http.NotFoundHandler()).ServeHTTP(w, controllerHTTPRequest(t, http.MethodPost, "drain-force", "", true))
			if w.Code != http.StatusOK {
				t.Fatalf("force stop = %d %s", w.Code, w.Body)
			}
		})
	}
}

func TestForcedControllerStopJournalsTheForceReason(t *testing.T) {
	testhome.Set(t, testhome.TempDir(t))
	d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
	t.Setenv("SPARKWING_HOME", d.layout.home)
	d.cfg.Runs = &runnerHTTPFixture{}
	d.journal = journal.NewWriter(d.layout.dir, 1, nil)
	w := httptest.NewRecorder()
	d.controllerHTTP(http.NotFoundHandler()).ServeHTTP(w, controllerHTTPRequest(t, http.MethodPost, "drain-force", "", true))
	d.journal.Close()
	records, _, err := journal.ReadWithStats(d.layout.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range records {
		if record.Kind == "shutdown" && record.Data["reason"] == "drain-force" {
			return
		}
	}
	t.Fatalf("forced stop did not journal its reason: response %d, records %+v", w.Code, records)
}

func TestForcedControllerStopRemovesAReusedStepSessionRecord(t *testing.T) {
	testhome.Set(t, testhome.TempDir(t))
	d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
	t.Setenv("SPARKWING_HOME", d.layout.home)
	unrelated := startAdmissionOrphan(t)
	registry := &runnerHTTPFixture{instance: localhostwire.LocalRunnerInstance{
		ID: "crashed", PID: unrelated.holder, ProcessBirth: "old owner", State: "draining",
	}}
	d.cfg.Runs = registry
	ledger := sessionledger.Open(paths.PathsAt(d.layout.home).SessionLedgerDir())
	if _, err := ledger.Record(sessionledger.Record{
		Run: "old-run", Node: "job", OwnerPID: unrelated.holder, OwnerBirth: "old owner",
		Handle: sessionledger.Handle{Kind: "session", LeaderPID: unrelated.root, SessionID: unrelated.root, LeaderBirth: "old leader"},
	}); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	d.controllerHTTP(http.NotFoundHandler()).ServeHTTP(w, controllerHTTPRequest(t, http.MethodPost, "drain-force", "", true))
	if w.Code != http.StatusOK {
		t.Errorf("force stop = %d %s", w.Code, w.Body)
	}
	if records, err := ledger.List(); err != nil || len(records) != 0 {
		t.Errorf("stale record remains: %v, %v", records, err)
	}
	state, err := registry.ReadLocalRunner(t.Context(), "", "crashed")
	if err != nil || state.State != "stopped" {
		t.Errorf("stale runner remains: %+v, %v", state, err)
	}
	if !processStillMatches(t, unrelated.root, unrelated.birth) || admissionProcessRunning(unrelated.child) != nil {
		t.Error("force signaled the unrelated session")
	}
}

func TestForcedControllerStopBootsOutLaunchdAfterRunnerExit(t *testing.T) {
	for _, bootoutMissing := range []bool{false, true} {
		t.Run(fmt.Sprint(bootoutMissing), func(t *testing.T) {
			testhome.Set(t, testhome.TempDir(t))
			d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
			t.Setenv("SPARKWING_HOME", d.layout.home)
			d.cfg.Runs = &runnerHTTPFixture{}
			d.launchedRunners = []localhostwire.LocalRunnerInstance{{ID: "starting"}}
			unit := LocalRunnerServiceName(d.layout.home, "starting")
			var calls []string
			d.runnerHost = crontimer.Host{
				GOOS: "darwin", SparkwingHome: d.layout.home, UID: 42,
				Exec: func(_ context.Context, name string, args ...string) (string, error) {
					if name != "launchctl" {
						t.Fatalf("unexpected manager %s", name)
					}
					target := args[len(args)-1]
					calls = append(calls, args[0]+" "+target)
					if args[0] == "kill" && strings.HasPrefix(target, "gui/") {
						return "No such process", os.ErrNotExist
					}
					if args[0] == "bootout" && bootoutMissing {
						return "Could not find service", os.ErrNotExist
					}
					return "", nil
				},
			}
			w := httptest.NewRecorder()
			d.controllerHTTP(http.NotFoundHandler()).ServeHTTP(w, controllerHTTPRequest(t, http.MethodPost, "drain-force", "", true))
			if want := []string{"kill gui/42/" + unit, "bootout gui/42/" + unit}; w.Code != http.StatusOK || !slices.Equal(calls, want) {
				t.Fatalf("force stop = %d %s, commands = %v", w.Code, w.Body, calls)
			}
		})
	}
}

func TestForcedControllerStopIgnoresInvalidLedgerOwners(t *testing.T) {
	for _, pid := range []int{0, 1, os.Getpid()} {
		t.Run(fmt.Sprint(pid), func(t *testing.T) {
			testhome.Set(t, testhome.TempDir(t))
			d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
			t.Setenv("SPARKWING_HOME", d.layout.home)
			unrelated := startAdmissionOrphan(t)
			d.cfg.Runs = &runnerHTTPFixture{}
			d.launchedRunners = []localhostwire.LocalRunnerInstance{{ID: "starting", PID: pid}}
			dir := filepath.Join(paths.PathsAt(d.layout.home).SessionLedgerDir(), "run", "job")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(sessionledger.Record{
				Run: "run", Node: "job", OwnerPID: pid,
				Handle: sessionledger.Handle{Kind: "session", LeaderPID: unrelated.root, SessionID: unrelated.root, LeaderBirth: unrelated.birth},
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "invalid.json"), data, 0o600); err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			d.controllerHTTP(http.NotFoundHandler()).ServeHTTP(w, controllerHTTPRequest(t, http.MethodPost, "drain-force", "", true))
			if w.Code != http.StatusOK {
				t.Errorf("force stop = %d %s", w.Code, w.Body)
			}
			if !processStillMatches(t, unrelated.root, unrelated.birth) || admissionProcessRunning(unrelated.child) != nil {
				t.Error("force signaled a session with an invalid owner")
			}
		})
	}
}
