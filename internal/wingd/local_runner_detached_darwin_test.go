package wingd

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/crontimer"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
)

func TestLocalRunnerStartsDetachedInItsHome(t *testing.T) {
	host := runnerSupervisorHost(t)
	host.GOOS = "darwin"
	host.Exec = func(_ context.Context, name string, args ...string) (string, error) {
		t.Errorf("asked a service manager to start the runner: %s %q", name, args)
		return "", nil
	}
	started := filepath.Join(host.Home, "started")
	if err := syscall.Mkfifo(started, 0o600); err != nil {
		t.Fatal(err)
	}
	host.Env["STARTED"] = started
	if err := os.WriteFile(host.Binary, []byte("#!/bin/sh\n{ pwd -P; printf '%s\\n' \"$CAPTURED\" \"$@\"; } >\"$STARTED\"\nexec sleep 60\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	var runner localhostwire.LocalRunnerInstance
	if err := StartLocalRunnerProcess(t.Context(), host, "instance", RunnerLimits{}, func(instance localhostwire.LocalRunnerInstance) { runner = instance }); err != nil {
		t.Fatal(err)
	}
	d := &Daemon{runnerHost: host}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := d.killLocalRunner(ctx, runner); err != nil {
			t.Error(err)
		}
	})
	if session, err := syscall.Getsid(runner.PID); err != nil || session != runner.PID || runner.ProcessBirth == "" {
		t.Fatalf("runner %+v is in session %d, %v", runner, session, err)
	}
	home, err := filepath.EvalSymlinks(host.SparkwingHome)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join(append([]string{home, host.Env["CAPTURED"]}, localRunnerArguments(host, "instance")[1:]...), "\n") + "\n"
	if got, err := os.ReadFile(started); err != nil || string(got) != want {
		t.Fatalf("runner started with %q, %v; want %q", got, err, want)
	}
}

func TestForceKillsARunnerOutsideItsOwnSession(t *testing.T) {
	command := exec.CommandContext(t.Context(), "/bin/sleep", "60")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- command.Wait() }()
	birth, err := admissionProcessBirth(command.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	d := &Daemon{runnerHost: crontimer.Host{GOOS: "darwin"}}
	if err := d.killLocalRunner(ctx, localhostwire.LocalRunnerInstance{ID: "older", PID: command.Process.Pid, ProcessBirth: birth}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
	case <-ctx.Done():
		t.Fatal("force stop left the runner alive")
	}
}

func TestLocalRunnerJobsInheritItsOpenFileLimit(t *testing.T) {
	var before syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &before); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &before); err != nil {
			t.Error(err)
		}
	})
	if err := SetLocalRunnerOpenFiles(); err != nil {
		t.Fatal(err)
	}
	output, err := exec.CommandContext(t.Context(), "/bin/sh", "-c", "ulimit -n").Output()
	if err != nil || strings.TrimSpace(string(output)) != "4096" {
		t.Fatalf("a job's open file limit = %q, %v", output, err)
	}
}
