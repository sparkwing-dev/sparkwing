//go:build !windows

package nodehost

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
)

// safety: the child ignores SIGTERM so only the escalation to SIGKILL ends it.
const stubbornChild = `(trap '' TERM; exec cat "$2") & echo $! > "$1"; `

func requireChildGone(t *testing.T, pidFile string) {
	t.Helper()
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("the cleanup wrote no child pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	processes, err := procgroup.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range processes {
		if p.PID == pid && !p.Terminated() {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("the cleanup's background child %d outlived it", pid)
		}
	}
}

func TestCleanupsBackgroundChildDoesNotOutliveIt(t *testing.T) {
	cleanups := &ProcessCleanups{}
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	mustRegisterCleanup(t, cleanups, "sh", "-c", stubbornChild+"exit 0", "sh", pidFile, cleanupPipe(t, dir, "hold").Name())
	var log bytes.Buffer
	if err := cleanups.run(cleanupContext(t), CleanupScope{Dir: dir, Log: &log, Env: shellEnv(t)}); err != nil {
		t.Fatal(err)
	}
	requireChildGone(t, pidFile)
	if strings.Contains(log.String(), "failed") {
		t.Fatalf("a cleanup that exited 0 was logged as failed:\n%s", log.String())
	}
}

func cleanupPipe(t *testing.T, dir, name string) *os.File {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	pipe, err := os.OpenFile(path, os.O_RDWR|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pipe.Close() })
	return pipe
}

type cleanupReadyLog struct {
	buffer bytes.Buffer
	cancel context.CancelFunc
}

func (l *cleanupReadyLog) Write(data []byte) (int, error) {
	n, err := l.buffer.Write(data)
	if bytes.Contains(l.buffer.Bytes(), []byte("cleanup child ready\n")) {
		l.cancel()
	}
	return n, err
}

func TestCancelledCleanupTakesItsBackgroundChildWithIt(t *testing.T) {
	cleanups := &ProcessCleanups{}
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	hold := cleanupPipe(t, dir, "hold")
	mustRegisterCleanup(t, cleanups, "sh", "-c", stubbornChild+`echo 'cleanup child ready'; exec cat "$2"`, "sh", pidFile, hold.Name())
	ctx, cancel := context.WithCancel(cleanupContext(t))
	defer cancel()
	log := cleanupReadyLog{cancel: cancel}
	if err := cleanups.run(ctx, CleanupScope{Dir: dir, Log: &log, Env: shellEnv(t)}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cleanup cancellation error=%v\n%s", err, log.buffer.String())
	}
	requireChildGone(t, pidFile)
	if !strings.Contains(log.buffer.String(), "cleanup sh failed: cancelled") {
		t.Fatalf("cleanup log:\n%s\nwant the cancellation", log.buffer.String())
	}
}

func TestCleanupIsKilledAtItsDeadline(t *testing.T) {
	cleanups := &ProcessCleanups{}
	dir := t.TempDir()
	hold := cleanupPipe(t, dir, "hold")
	mustRegisterCleanup(t, cleanups, "sh", "-c", `exec cat "$1"`, "sh", hold.Name(), "s3cret-arg")
	var log bytes.Buffer
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if err := cleanups.run(ctx, CleanupScope{Dir: dir, Log: &log, Env: shellEnv(t)}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cleanup deadline error=%v", err)
	}
	if out := log.String(); !strings.Contains(out, "cleanup sh failed: timed out") || strings.Contains(out, "s3cret-arg") {
		t.Fatalf("cleanup log:\n%s\nwant a timeout naming only sh", out)
	}
}
