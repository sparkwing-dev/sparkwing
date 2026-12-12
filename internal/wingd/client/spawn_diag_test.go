package client

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/wingd"
)

func TestEnsureDaemon_SurfacesDaemonBindFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.5s of real work; the fast class runs under -short")
	}
	home := shortHome(t)
	stateDir, err := wingd.StateDir(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sock, err := wingd.EnsureSocketPath(home)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		listener, err := wingd.ListenSocket(sock)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = listener.Close() })
	} else if err := os.MkdirAll(filepath.Join(sock, "block"), 0o700); err != nil {
		t.Fatal(err)
	}
	logPath, _ := wingd.LogPath(home)

	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	var bindErr error
	spawn := func(h, v string) error {
		d, derr := wingd.New(wingd.Config{Home: h, Version: v, Sampler: bindDiagnosticSampler{}})
		if derr != nil {
			return derr
		}
		bindErr = d.Run(ctx)
		if bindErr != nil {
			if f, ferr := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); ferr == nil {
				fmt.Fprintf(f, "sparkwing error: %v\n", bindErr)
				_ = f.Close()
			}
		}
		return nil
	}

	_, err = EnsureDaemon(ctx, Options{
		Home:        home,
		Spawn:       spawn,
		DialTimeout: 200 * time.Millisecond,
		Backoff:     20 * time.Millisecond,
	})
	if err == nil {
		t.Fatal("expected EnsureDaemon to fail when the daemon cannot bind")
	}
	if bindErr == nil || !strings.HasPrefix(bindErr.Error(), "wingd: listen "+sock+": ") {
		t.Fatalf("daemon returned %v, want listener failure at %s", bindErr, sock)
	}
	if !strings.Contains(err.Error(), bindErr.Error()) {
		t.Fatalf("error should surface the daemon bind failure, got: %v", err)
	}
	if !strings.Contains(err.Error(), logPath) {
		t.Fatalf("error should name the daemon log path %q, got: %v", logPath, err)
	}
}

type bindDiagnosticSampler struct{}

func (bindDiagnosticSampler) Sample() (wingd.HostStat, error) {
	return wingd.HostStat{TotalCores: 1, TotalMemoryBytes: 1 << 30, FreeMemoryBytes: 1 << 30, CPUMeasured: true, MemoryMeasured: true}, nil
}

func (s bindDiagnosticSampler) SampleWithOwned([]wingd.OwnedRoot, float64) (wingd.HostStat, map[int]float64, bool, error) {
	stat, err := s.Sample()
	return stat, nil, true, err
}
