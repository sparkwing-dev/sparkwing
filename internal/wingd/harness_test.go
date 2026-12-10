package wingd_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	"github.com/sparkwing-dev/sparkwing/internal/wingd/client"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

type fakeSampler struct {
	mu   sync.Mutex
	stat wingd.HostStat
}

func newFakeSampler(cores float64, mem uint64) *fakeSampler {
	return &fakeSampler{stat: wingd.HostStat{
		TotalCores:       cores,
		TotalMemoryBytes: mem,
		FreeMemoryBytes:  mem,
		CPUMeasured:      true,
		LoadMeasured:     true,
		MemoryMeasured:   true,
	}}
}

func (f *fakeSampler) Sample() (wingd.HostStat, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stat, nil
}

func (f *fakeSampler) SampleWithOwned(roots []wingd.OwnedRoot, _ float64) (wingd.HostStat, map[int]float64, bool, error) {
	stat, err := f.Sample()
	owned := make(map[int]float64, len(roots))
	for _, root := range roots {
		owned[root.PID] = 0
	}
	return stat, owned, true, err
}

func (f *fakeSampler) set(stat wingd.HostStat) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stat = stat
}

func shortHome(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "wd")
	if err != nil {
		dir = t.TempDir()
	} else {
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
	}
	return dir
}

type testDaemon struct {
	d        *wingd.Daemon
	done     chan error
	finished chan struct{}
	stop     context.CancelFunc
}

func startDaemon(t *testing.T, cfg wingd.Config) *testDaemon {
	t.Helper()
	if cfg.Home == "" {
		cfg.Home = shortHome(t)
	}
	if cfg.AdmissionStore == nil {
		state, err := store.Open(filepath.Join(cfg.Home, "state.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := state.Close(); err != nil {
				t.Error(err)
			}
		})
		cfg.AdmissionStore = state
	}
	if cfg.Version == "" {
		cfg.Version = "v1.0.0"
	}
	if cfg.Sampler == nil {
		cfg.Sampler = newFakeSampler(64, 64<<30)
	}
	d, err := wingd.New(cfg)
	if err != nil {
		t.Fatalf("new daemon: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	td := &testDaemon{d: d, done: make(chan error, 1), finished: make(chan struct{}), stop: cancel}
	go func() {
		defer close(td.finished)
		td.done <- d.Run(ctx)
	}()
	t.Cleanup(func() { td.stopAndWait(t) })
	ready, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	select {
	case <-d.Ready():
	case err := <-td.done:
		t.Fatalf("daemon exited before ready: %v", err)
	case <-ready.Done():
		t.Fatal("daemon never became ready")
	}
	return td
}

func (td *testDaemon) stopAndWait(t *testing.T) {
	t.Helper()
	td.stop()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	select {
	case <-td.finished:
	case <-ctx.Done():
		t.Error("daemon did not stop during test cleanup")
	}
}

func (td *testDaemon) waitExit(t *testing.T, within time.Duration) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), within)
	defer cancel()
	select {
	case err := <-td.done:
		return err
	case <-ctx.Done():
		t.Fatalf("daemon did not exit within %s", within)
		return nil
	}
}

func errSpawn(string, string) error {
	return errors.New("spawn not expected: daemon already running")
}

func ensure(t *testing.T, home, version string) *client.Client {
	t.Helper()
	if version == "" {
		version = "v1.0.0"
	}
	cl, err := client.EnsureDaemon(context.Background(), client.Options{
		Home:        home,
		Version:     version,
		Spawn:       errSpawn,
		DialTimeout: time.Second,
		Backoff:     10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("ensure daemon: %v", err)
	}
	t.Cleanup(func() { _ = cl.Close() })
	return cl
}

func semReq(runID, key string, capacity, cost int, policy wingwire.Policy) wingwire.AdmissionRequest {
	return wingwire.AdmissionRequest{
		RunID:     wingwire.HolderRef(runID),
		Resources: wingwire.HostResources{Cores: 0.1},
		Semaphores: []wingwire.SemaphoreClaim{
			{Name: key, Capacity: capacity, Cost: cost, Policy: policy},
		},
	}
}

type acquireResult struct {
	lease *client.Lease
	err   error
}

func acquireAsync(t *testing.T, cl *client.Client, req wingwire.AdmissionRequest) (<-chan wingwire.Queued, <-chan acquireResult) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	positions := make(chan wingwire.Queued, 8)
	result := make(chan acquireResult, 1)
	go func() {
		defer close(finished)
		lease, err := cl.Acquire(ctx, req, func(q wingwire.Queued) {
			select {
			case positions <- q:
			default:
			}
		})
		result <- acquireResult{lease: lease, err: err}
	}()
	t.Cleanup(func() {
		cancel()
		<-finished
	})
	return positions, result
}

func mustAcquire(t *testing.T, cl *client.Client, req wingwire.AdmissionRequest) *client.Lease {
	t.Helper()
	lease, err := cl.Acquire(context.Background(), req, nil)
	if err != nil {
		t.Fatalf("acquire %s: %v", req.RunID, err)
	}
	return lease
}

func waitResult(t *testing.T, ch <-chan acquireResult, within time.Duration) acquireResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), within)
	defer cancel()
	select {
	case r := <-ch:
		return r
	case <-ctx.Done():
		t.Fatal("acquire did not resolve in time")
		return acquireResult{}
	}
}
