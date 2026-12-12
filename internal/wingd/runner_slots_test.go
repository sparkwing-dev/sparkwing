package wingd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"
)

func TestRunnerSlotsHeartbeatAndRemoval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		home, id := t.TempDir(), "runner"
		path := runnerSlotsPath(home, id)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			PublishRunnerSlots(ctx, home, id, func() (int, int) { return 0, 2 })
		}()
		synctest.Wait()
		initial, ok := ReadRunnerSlots(home, id, time.Now())
		if !ok || initial.Used != 0 || initial.Capacity != 2 {
			t.Fatalf("initial sample: %+v, fresh=%t", initial, ok)
		}
		for _, now := range []time.Time{initial.Sampled.Add(-time.Nanosecond), initial.Sampled.Add(6*time.Second + time.Nanosecond)} {
			if _, ok := ReadRunnerSlots(home, id, now); ok {
				t.Errorf("accepted sample at age %s", now.Sub(initial.Sampled))
			}
		}
		writes, last := 0, initial.Sampled
		for range 30 {
			time.Sleep(2 * time.Second)
			synctest.Wait()
			slots, ok := ReadRunnerSlots(home, id, time.Now())
			if !ok {
				t.Fatal("idle heartbeat went stale")
			}
			if !slots.Sampled.Equal(last) {
				writes++
				last = slots.Sampled
			}
		}
		t.Logf("idle sample writes in one minute: %d", writes)
		if writes != 15 {
			t.Errorf("idle sample writes in one minute: %d, want 15", writes)
		}
		cancel()
		<-done
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("sample after stop: %v", err)
		}
	})
}
