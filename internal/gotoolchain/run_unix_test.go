//go:build !windows

package gotoolchain

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
)

func failToolchainCleanup(t *testing.T) error {
	t.Helper()
	failure := errors.New("process table unavailable")
	original := toolchainDescendantProbe
	t.Cleanup(func() { toolchainDescendantProbe = original })
	toolchainDescendantProbe = func(int, bool, bool) (bool, error) { return false, failure }
	return failure
}

func TestRunKeepsASuccessfulBuildWhenCleanupFails(t *testing.T) {
	if err := procgroup.Supported(); err != nil {
		t.Skipf("process groups unsupported: %v", err)
	}
	failToolchainCleanup(t)

	if err := Run(context.Background(), exec.Command("sh", "-c", "exit 0")); err != nil {
		t.Fatalf("a build that exited zero was reported as failed: %v", err)
	}
}

func TestRunFailsOnANonZeroExit(t *testing.T) {
	if err := procgroup.Supported(); err != nil {
		t.Skipf("process groups unsupported: %v", err)
	}

	err := Run(context.Background(), exec.Command("sh", "-c", "exit 3"))
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("run returned %v, want the command's own exit status", err)
	}
	if exit.ExitCode() != 3 {
		t.Fatalf("exit code = %d, want 3", exit.ExitCode())
	}
}

func TestRunFailsOnANonZeroExitWhenCleanupAlsoFails(t *testing.T) {
	if err := procgroup.Supported(); err != nil {
		t.Skipf("process groups unsupported: %v", err)
	}
	failure := failToolchainCleanup(t)

	err := Run(context.Background(), exec.Command("sh", "-c", "exit 3"))
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("run returned %v, want the command's own exit status", err)
	}
	if errors.Is(err, failure) || errors.Is(err, procgroup.ErrCleanup) {
		t.Fatalf("run returned the cleanup failure %v instead of the build's own", err)
	}
}

func TestRunReportsCancellation(t *testing.T) {
	if err := procgroup.Supported(); err != nil {
		t.Skipf("process groups unsupported: %v", err)
	}
	failToolchainCleanup(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready, signal, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ready.Close() }()
	cmd := exec.Command("sh", "-c", "echo started; exec sleep 10")
	cmd.Stdout = signal
	go func() {
		_, _ = bufio.NewReader(ready).ReadString('\n')
		cancel()
	}()
	err = Run(ctx, cmd)
	_ = signal.Close()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("run returned %v, want the cancellation", err)
	}
}

func TestCancelledProbeStopsItsChildren(t *testing.T) {
	if err := procgroup.Supported(); err != nil {
		t.Skipf("process groups unsupported: %v", err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/pipeline\n\ngo 1.26.8\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	fifo := filepath.Join(bin, "child.pid")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n/bin/sleep 600 &\necho $! > '" + fifo + "'\nwait\n"
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(script), 0o700); err != nil { //nolint:gosec // an executable stub is the point
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := BuildEnv(ctx, dir, []string{"PATH=" + bin}, "")
		done <- err
	}()
	data, err := os.ReadFile(fifo)
	if err != nil {
		t.Fatal(err)
	}
	child, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v", err)
	}
	processes, err := procgroup.List()
	if err != nil {
		t.Fatal(err)
	}
	// An exited child may remain a zombie until its new parent reaps it.
	for _, process := range processes {
		if process.PID == child && !process.Terminated() {
			t.Fatalf("the probe's child %d survived cancellation in state %q", child, process.State)
		}
	}
}

func TestRunHoldingProjectStopsTheCommandAndItsChildrenAtTheLimit(t *testing.T) {
	original := projectHoldLimit
	t.Cleanup(func() { projectHoldLimit = original })
	projectHoldLimit = time.Second
	alive, held, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer alive.Close()
	// safety: far past the limit, so a command that outlives the limit ends here with another error.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", "sleep 60 & wait")
	cmd.Dir = t.TempDir()
	// safety: the child holds the pipe open for as long as it lives, and outlives a kill of the shell alone.
	cmd.ExtraFiles = []*os.File{held}

	err = RunHoldingProject(ctx, cmd)

	want := "stopped after 1s so other sparkwing commands can edit the project; to finish, run `sh -c sleep 60 & wait` in " + cmd.Dir
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), want) {
		t.Errorf("RunHoldingProject = %v, want an error with %q", err, want)
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	pipe := int(alive.Fd())
	if err := syscall.SetNonblock(pipe, true); err != nil {
		t.Fatal(err)
	}
	if n, err := syscall.Read(pipe, make([]byte, 1)); n != 0 || err != nil {
		t.Errorf("reading the pipe the child holds = %d, %v; want its end, because no child is left", n, err)
	}
}
