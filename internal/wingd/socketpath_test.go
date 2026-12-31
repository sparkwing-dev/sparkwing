package wingd

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func testSocketBase(t *testing.T) string {
	t.Helper()
	base, err := socketBaseDir()
	if err != nil {
		t.Fatal(err)
	}
	return base
}

func deepHome(t *testing.T) string {
	t.Helper()
	home := filepath.Join(t.TempDir(), strings.Repeat("nested-segment/", 12))
	return home
}

func TestSocketPath_StaysShortForDeepHome(t *testing.T) {
	home := deepHome(t)

	underHome := filepath.Join(home, "wingd", "api.sock")
	if len(underHome) < maxSunPath() {
		t.Fatalf("test home not deep enough: under-home socket is %d bytes, need >= %d", len(underHome), maxSunPath())
	}

	sock, err := EnsureSocketPath(home)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && len(sock) >= maxSunPath() {
		t.Fatalf("resolved socket %q is %d bytes, over the %d-byte limit", sock, len(sock), maxSunPath())
	}
	if base := testSocketBase(t); !strings.HasPrefix(sock, base) {
		t.Errorf("socket %q not under socket base %q", sock, base)
	}

	lock, _ := LockPath(home)
	if !strings.HasPrefix(lock, home) {
		t.Errorf("lock %q left the home %q", lock, home)
	}
}

func TestSocketPath_DistinctPerHome(t *testing.T) {
	a, _ := EnsureSocketPath(t.TempDir())
	b, _ := EnsureSocketPath(t.TempDir())
	if a == b {
		t.Fatalf("distinct homes shared socket %q", a)
	}
}

func TestValidateSocketPath_RejectsOverLength(t *testing.T) {
	long := "/tmp/" + strings.Repeat("x", maxSunPath())
	err := ValidateSocketPath(long)
	if runtime.GOOS == "windows" {
		if err != nil {
			t.Fatalf("hashed pipe name acquired a Unix path limit: %v", err)
		}
		return
	}
	if err == nil {
		t.Fatal("expected an over-length socket path to be rejected")
	}
	if !strings.Contains(err.Error(), long) {
		t.Errorf("error should name the path, got: %v", err)
	}
	if ValidateSocketPath("/tmp/sparkwing-0-abc/d.sock") != nil {
		t.Error("a short socket path should validate")
	}
}

func TestDaemon_BindsUnderDeepHome(t *testing.T) {
	wait, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	home := deepHome(t)
	d, err := New(Config{Home: home, Version: "v1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- d.Run(ctx) }()

	select {
	case <-d.Ready():
	case err := <-errc:
		cancel()
		t.Fatalf("daemon exited before serving under deep home: %v", err)
	case <-wait.Done():
		cancel()
		t.Fatal("daemon never became ready under deep home")
	}
	cancel()
	select {
	case <-errc:
	case <-wait.Done():
		t.Fatal("daemon did not stop after cancel")
	}
	if _, err := os.Stat(filepath.Dir(d.layout.sock)); !os.IsNotExist(err) {
		t.Errorf("socket directory remains after clean daemon exit: %v", err)
	}
}
