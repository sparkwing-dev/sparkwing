package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/apierrhttp"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func blockSocket(t *testing.T, home string) {
	t.Helper()
	sock, err := wingd.EnsureSocketPath(home)
	if err != nil {
		t.Fatalf("socket path: %v", err)
	}
	dir := filepath.Dir(sock)
	if runtime.GOOS == "windows" {
		file, err := os.OpenFile(dir, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(dir) })
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir socket dir: %v", err)
	}
	if err := os.WriteFile(sock, nil, 0o600); err != nil {
		t.Fatalf("place socket file: %v", err)
	}
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatalf("chmod socket dir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
}

func TestQuery_UnreachableSocketIsNotAnIdleMachine(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reaches a socket whatever its directory mode")
	}
	home := shortHome(t)
	blockSocket(t, home)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := Query(ctx, Options{Home: home, DialTimeout: 200 * time.Millisecond, Backoff: 10 * time.Millisecond})
	if !errors.Is(err, errDaemonUnreachable) {
		t.Fatalf("Query against a blocked socket: got %v, want errDaemonUnreachable", err)
	}
	if !errors.Is(err, os.ErrPermission) {
		t.Errorf("error does not retain socket directory refusal: %v", err)
	}
	if errors.Is(err, ErrNoDaemon) {
		t.Errorf("a blocked socket was reported as no daemon running: %v", err)
	}
	if runtime.GOOS != "windows" && !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("error does not name why the socket refused to answer: %v", err)
	}
}

func TestQuery_AbsentSocketStaysNoDaemon(t *testing.T) {
	home := shortHome(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := Query(ctx, Options{Home: home, DialTimeout: 200 * time.Millisecond, Backoff: 10 * time.Millisecond})
	if !errors.Is(err, ErrNoDaemon) {
		t.Fatalf("Query with nothing listening: got %v, want ErrNoDaemon", err)
	}
	if errors.Is(err, errDaemonUnreachable) {
		t.Errorf("an idle machine was reported as unreachable: %v", err)
	}
}

func TestProbe_TellsAnUnreachableSocketFromAnAbsentOne(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reaches a socket whatever its directory mode")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	absent := shortHome(t)
	absentSock, err := wingd.EnsureSocketPath(absent)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Probe(ctx, absentSock); !errors.Is(err, ErrNoDaemon) {
		t.Errorf("probe of an unserved socket: got %v, want ErrNoDaemon", err)
	}

	blocked := shortHome(t)
	blockSocket(t, blocked)
	blockedSock, err := wingd.EnsureSocketPath(blocked)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Probe(ctx, blockedSock); !errors.Is(err, errDaemonUnreachable) {
		t.Errorf("probe of a blocked socket: got %v, want errDaemonUnreachable", err)
	}
}

func TestDaemonUnreachable_DoesNotClaimAnUnobservedExit(t *testing.T) {
	home := shortHome(t)
	logPath, err := wingd.LogPath(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logPath,
		[]byte("wingd: starting\nsparkwing error: wingd: listen /tmp/x/d.sock: bind: operation not permitted\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	err = daemonUnreachable(home, "/tmp/x/d.sock", 1, errors.New("dial timeout"), nil)
	first, _, _ := strings.Cut(err.Error(), "\n")
	if !strings.Contains(first, "did not become reachable after 1 start attempt") {
		t.Fatalf("first line does not state the observed failure: %q", first)
	}
	if strings.Contains(err.Error(), "exited") {
		t.Fatalf("error claims an unobserved process exit: %v", err)
	}
	if !strings.Contains(err.Error(), logPath) {
		t.Errorf("error dropped the daemon log path %q: %v", logPath, err)
	}
	if !errors.Is(err, errDaemonUnreachable) {
		t.Errorf("a daemon that never served did not wrap errDaemonUnreachable: %v", err)
	}
}

func TestEnsureDaemonNamesTheProbeFailureItWaitedOn(t *testing.T) {
	home := shortHome(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var probes atomic.Int32
	serveHTTPFixture(t, home, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if probes.Add(1) == 4 {
			cancel()
			return
		}
		_ = apierrhttp.Write(w, &apierr.Error{Code: "unavailable", Message: "store is locked"})
	}))
	var logged []string
	_, err := EnsureDaemon(ctx, Options{
		Home: home, Version: "test", Backoff: time.Millisecond,
		Spawn: func(string, string) error { t.Error("spawned over a controller that answers"); return nil },
		Logf:  func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) },
	})
	if !errors.Is(err, errDaemonUnreachable) || !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "store is locked") {
		t.Fatalf("wait on a failing probe = %v, want the context error and the controller's answer", err)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "store is locked") {
		t.Fatalf("logged %q, want the probe failure once", logged)
	}
}
