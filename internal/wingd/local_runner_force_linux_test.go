package wingd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/crontimer"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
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
			job.stop()

			read, write, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer read.Close()
			defer write.Close()
			runner := exec.Command("/bin/sh", "-c", "cat <&3 & echo $!; wait")
			runner.ExtraFiles = []*os.File{read}
			if err := configureDetachedLocalRunner(runner); err != nil {
				t.Fatal(err)
			}
			stdout, err := runner.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := runner.Start(); err != nil {
				t.Fatal(err)
			}
			birth, err := admissionProcessBirth(runner.Process.Pid)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				_ = killAdmissionExecution(runner.Process.Pid, birth)
				_ = runner.Wait()
			}()
			var child int
			if _, err := fmt.Fscan(bufio.NewReader(stdout), &child); err != nil {
				t.Fatal(err)
			}
			childBirth, err := admissionProcessBirth(child)
			if err != nil {
				t.Fatal(err)
			}
			registry := &runnerHTTPFixture{instance: localhostwire.LocalRunnerInstance{
				ID: "fixture", PID: runner.Process.Pid, ProcessBirth: birth, State: "active",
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
			if w.Code != http.StatusUnauthorized || !processStillMatches(t, runner.Process.Pid, birth) {
				t.Fatalf("unverified stop = %d %s", w.Code, w.Body)
			}
			w = httptest.NewRecorder()
			handler.ServeHTTP(w, controllerHTTPRequest(t, http.MethodPost, "drain-force", "", true))
			if w.Code != http.StatusOK {
				t.Fatalf("forced stop = %d %s", w.Code, w.Body)
			}
			if processStillMatches(t, runner.Process.Pid, birth) || processStillMatches(t, child, childBirth) {
				t.Fatal("forced stop acknowledged a live runner session")
			}
			if err := admissionProcessRunning(job.child); !errors.Is(err, procgroup.ErrProcessAbsent) {
				t.Fatalf("force left an orphaned job process: %v", err)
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
						return "Unit is not active", errors.New("no process yet")
					}
					return "", nil
				}
				if len(args) < 2 || args[1] != "list-units" {
					t.Fatalf("unexpected systemctl request %v", args)
				}
				if kills == 2 {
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
		if w.Code != http.StatusOK || kills != 2 {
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
			d.runnerHost = crontimer.Host{
				GOOS: "linux", SparkwingHome: d.layout.home,
				Stat: func(string) (os.FileInfo, error) { return os.Stat(d.layout.home) },
				Exec: func(context.Context, string, ...string) (string, error) {
					return "[]", nil
				},
			}
			handler := d.controllerHTTP(http.NotFoundHandler())
			force := controllerHTTPRequest(t, http.MethodPost, "drain-force", "", true)
			ctx, cancel := context.WithCancel(force.Context())
			cancel()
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
