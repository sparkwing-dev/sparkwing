//go:build !windows

package wingd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestPeerUID_ReadsTheConnectingUser(t *testing.T) {
	sock := filepath.Join(shortSocketBase(t), "d.sock")
	ln := listenAt(t, sock)

	client, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	server, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Close() }()

	uid, known, err := peerUID(server)
	if err != nil {
		t.Fatalf("peerUID: %v", err)
	}
	if !known {
		t.Skip("this platform does not report unix socket peer credentials")
	}
	if uid != os.Getuid() {
		t.Fatalf("peerUID = %d, want this process's uid %d", uid, os.Getuid())
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		peer, err := acceptedPeerIdentity(server)
		if err != nil || peer.PID != os.Getpid() {
			t.Fatalf("socket peer PID = %d, want %d (error %v)", peer.PID, os.Getpid(), err)
		}
	}
	if err := checkPeerCredentials(server); err != nil {
		t.Fatalf("checkPeerCredentials refused this user's own connection: %v", err)
	}
}

func TestCheckPeerCredentials_UsesTheUIDThePlatformReports(t *testing.T) {
	self := os.Getuid()
	cases := []struct {
		name    string
		uid     int
		known   bool
		err     error
		wantErr string
	}{
		{name: "this user", uid: self, known: true},
		{name: "credentials unavailable", uid: 0, known: false, wantErr: "peer identity unavailable"},
		{name: "another user", uid: self + 1, known: true, wantErr: fmt.Sprintf("refused a connection from uid %d", self+1)},
		{name: "read failure", uid: 0, known: false, err: errors.New("getsockopt broke"), wantErr: "getsockopt broke"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			restore := readPeerUID
			readPeerUID = func(net.Conn) (int, bool, error) { return tc.uid, tc.known, tc.err }
			defer func() { readPeerUID = restore }()

			err := checkPeerCredentials(nil)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("checkPeerCredentials = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatal("checkPeerCredentials admitted a connection it should refuse")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error %q does not report %q", err, tc.wantErr)
			}
		})
	}
}

func TestDaemon_AcceptLoopClosesAForeignConnection(t *testing.T) {
	restore := readPeerUID
	foreign := os.Getuid() + 1
	readPeerUID = func(net.Conn) (int, bool, error) { return foreign, true, nil }
	defer func() { readPeerUID = restore }()

	refused := make(chan struct{}, 2)
	served := startLoggingDaemon(t, func(format string, args ...any) {
		if strings.Contains(fmt.Sprintf(format, args...), fmt.Sprintf("refused a connection from uid %d", foreign)) {
			refused <- struct{}{}
		}
	})
	for name, sock := range map[string]string{"API socket": served.apiSock, "legacy socket": served.sock} {
		t.Run(name, func(t *testing.T) {
			c, err := net.Dial("unix", sock)
			if err != nil {
				t.Fatalf("dial daemon: %v", err)
			}
			defer func() { _ = c.Close() }()
			_, _ = c.Write([]byte("GET /api/v1/local/controller/probe HTTP/1.1\r\nHost: local\r\n\r\n"))
			_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
			buf := make([]byte, 1)
			if n, rerr := c.Read(buf); n > 0 || rerr == nil {
				t.Fatalf("daemon answered a connection reported as uid %d (read %d bytes, err %v)", foreign, n, rerr)
			}

			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			select {
			case <-refused:
			case <-ctx.Done():
				t.Fatal("daemon did not record the refusal")
			}
		})
	}
}

const peerCredHelperSocket = "WINGD_PEERCRED_HELPER_SOCKET"

func TestPeerCredHelperProcess(t *testing.T) {
	sock := os.Getenv(peerCredHelperSocket)
	if sock == "" {
		t.Skip("re-exec entry point for TestDaemon_DropsAForeignUser")
	}
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatalf("helper uid %d could not reach the socket: %v", os.Getuid(), err)
	}
	defer func() { _ = c.Close() }()
	_, _ = c.Write([]byte("GET /api/v1/local/controller/probe HTTP/1.1\r\nHost: local\r\n\r\n"))
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 1)
	if n, _ := c.Read(buf); n > 0 {
		t.Fatalf("daemon answered a connection from uid %d", os.Getuid())
	}
}

func TestDaemon_DropsAForeignUser(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skipf("running as uid %d; only root can run the helper as a different user", os.Getuid())
	}
	const foreignUID = 65534

	var mu sync.Mutex
	var logs strings.Builder
	sock := startLoggingDaemon(t, func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		fmt.Fprintf(&logs, format+"\n", args...)
	}).apiSock

	// safety: loosen the file modes so only the credential check can refuse the
	// helper, not the directory or socket permissions.
	if err := os.Chmod(filepath.Dir(sock), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sock, 0o666); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=TestPeerCredHelperProcess", "-test.v")
	cmd.Env = append(os.Environ(), peerCredHelperSocket+"="+sock)
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: foreignUID, Gid: foreignUID}}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("helper as uid %d failed: %v\n%s", foreignUID, err, out)
	}

	mu.Lock()
	got := logs.String()
	mu.Unlock()
	if !strings.Contains(got, "refused a connection from uid 65534") {
		t.Fatalf("daemon log does not record the refusal:\n%s", got)
	}
}

func startLoggingDaemon(t *testing.T, logf func(format string, args ...any)) layout {
	t.Helper()
	d, err := New(Config{Home: t.TempDir(), Version: "v1.0.0", Logf: logf})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- d.Run(ctx) }()
	ready, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	select {
	case <-d.Ready():
	case err := <-errc:
		cancel()
		t.Fatalf("daemon exited before serving: %v", err)
	case <-ready.Done():
		cancel()
		t.Fatal("daemon never became ready")
	}
	t.Cleanup(func() {
		cancel()
		ctx, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		select {
		case <-errc:
		case <-ctx.Done():
			t.Error("daemon did not stop after cancel")
		}
	})
	return d.layout
}
