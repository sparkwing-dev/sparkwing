package main

import (
	"context"
	"maps"
	"slices"
	"sync/atomic"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
)

const pendingRunnerSampleInterval = 10 * time.Second

type pendingRunnerSnapshot struct {
	slots wingd.RunnerSlots
	waits map[string]time.Time
}

type pendingRunnerMonitor struct {
	current atomic.Pointer[pendingRunnerSnapshot]
}

func (m *pendingRunnerMonitor) observe(slots wingd.RunnerSlots, waits map[string]time.Time) {
	if slots.Capacity > 0 {
		m.current.Store(&pendingRunnerSnapshot{slots: slots, waits: waits})
	} else {
		m.current.Store(nil)
	}
}

func (m *pendingRunnerMonitor) status(runID string) *controllerwire.RunnerSlotWait {
	snapshot := m.current.Load()
	if snapshot == nil || time.Since(snapshot.slots.Sampled) > pendingRunnerSampleInterval+5*time.Second || snapshot.slots.Used < snapshot.slots.Capacity {
		return nil
	}
	if _, waiting := snapshot.waits[runID]; !waiting {
		return nil
	}
	return &controllerwire.RunnerSlotWait{Used: snapshot.slots.Used, Capacity: snapshot.slots.Capacity}
}

func (m *pendingRunnerMonitor) queue() []controllerwire.QueuedRunnerSlotWait {
	snapshot := m.current.Load()
	if snapshot == nil || time.Since(snapshot.slots.Sampled) > pendingRunnerSampleInterval+5*time.Second || snapshot.slots.Used < snapshot.slots.Capacity {
		return nil
	}
	var queue []controllerwire.QueuedRunnerSlotWait
	for _, id := range slices.Sorted(maps.Keys(snapshot.waits)) {
		queue = append(queue, controllerwire.QueuedRunnerSlotWait{RunID: id, RunnerSlotWait: controllerwire.RunnerSlotWait{Used: snapshot.slots.Used, Capacity: snapshot.slots.Capacity}})
	}
	return queue
}

func (m *pendingRunnerMonitor) sample(ctx context.Context, home string, pending func(context.Context, time.Time) (map[string]time.Time, error), checks <-chan string) {
	var sampled time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case id := <-checks:
			if id == "" {
				m.current.Store(nil)
				sampled = time.Time{}
				continue
			}
			now := time.Now()
			if now.Sub(sampled) < pendingRunnerSampleInterval {
				continue
			}
			sampled = now
			probe, cancel := context.WithTimeout(ctx, 2*time.Second)
			waits, err := pending(probe, now)
			cancel()
			if err != nil {
				m.current.Store(nil)
				continue
			}
			slots, ok := wingd.ReadRunnerSlots(home, id, time.Now())
			if !ok {
				slots = wingd.RunnerSlots{}
			}
			m.observe(slots, waits)
		}
	}
}
