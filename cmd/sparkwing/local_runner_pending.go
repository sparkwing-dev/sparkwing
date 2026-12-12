package main

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync/atomic"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
)

const (
	pendingRunnerSampleInterval = 10 * time.Second
	// safety: The threshold leaves ordinary claim polling and transient controller delays time to clear.
	pendingRunnerWarningInterval = 3 * time.Minute
)

type pendingRunnerSnapshot struct {
	slots wingd.RunnerSlots
	waits map[string]time.Time
}

type pendingRunnerMonitor struct {
	current     atomic.Pointer[pendingRunnerSnapshot]
	lastWarning time.Time
}

func (m *pendingRunnerMonitor) observe(now time.Time, slots wingd.RunnerSlots, waits map[string]time.Time) (time.Duration, bool) {
	var oldest time.Duration
	for _, available := range waits {
		oldest = max(oldest, now.Sub(available))
	}
	if slots.Capacity > 0 {
		m.current.Store(&pendingRunnerSnapshot{slots: slots, waits: waits})
	} else {
		m.current.Store(nil)
	}
	if oldest < pendingRunnerWarningInterval || (!m.lastWarning.IsZero() && now.Sub(m.lastWarning) < pendingRunnerWarningInterval) {
		return oldest, false
	}
	m.lastWarning = now
	return oldest, true
}

func (m *pendingRunnerMonitor) saturated() *pendingRunnerSnapshot {
	snapshot := m.current.Load()
	if snapshot == nil || snapshot.slots.Used < snapshot.slots.Capacity {
		return nil
	}
	age := time.Since(snapshot.slots.Sampled)
	if age < 0 || age > pendingRunnerSampleInterval+5*time.Second {
		return nil
	}
	return snapshot
}

func (m *pendingRunnerMonitor) status(runID string) *controllerwire.RunnerSlotWait {
	snapshot := m.saturated()
	if snapshot == nil {
		return nil
	}
	if _, waiting := snapshot.waits[runID]; !waiting {
		return nil
	}
	return &controllerwire.RunnerSlotWait{Used: snapshot.slots.Used, Capacity: snapshot.slots.Capacity}
}

func (m *pendingRunnerMonitor) queue() []controllerwire.QueuedRunnerSlotWait {
	snapshot := m.saturated()
	if snapshot == nil {
		return nil
	}
	var queue []controllerwire.QueuedRunnerSlotWait
	for _, id := range slices.Sorted(maps.Keys(snapshot.waits)) {
		queue = append(queue, controllerwire.QueuedRunnerSlotWait{RunID: id, RunnerSlotWait: controllerwire.RunnerSlotWait{Used: snapshot.slots.Used, Capacity: snapshot.slots.Capacity}})
	}
	return queue
}

func (m *pendingRunnerMonitor) sample(ctx context.Context, home string, pending func(context.Context, time.Time) (map[string]time.Time, error), journal func(string, map[string]any), checks <-chan string) {
	var sampled time.Time
	var previousID string
	for {
		select {
		case <-ctx.Done():
			return
		case id := <-checks:
			if id != previousID {
				m.current.Store(nil)
				sampled = time.Time{}
				previousID = id
			}
			if id == "" {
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
			oldest, warn := m.observe(now, slots, waits)
			if warn {
				reportPendingRunnerWait(len(waits), slots, oldest, journal)
			}
		}
	}
}

func reportPendingRunnerWait(count int, slots wingd.RunnerSlots, oldest time.Duration, journal func(string, map[string]any)) {
	used := "unavailable"
	if slots.Capacity > 0 {
		used = fmt.Sprintf("%d/%d", slots.Used, slots.Capacity)
	}
	slog.Warn("runs pending without a runner claim", "pending_runs", count, "runner_slots", used, "oldest_wait", oldest.Round(time.Second))
	if journal != nil {
		journal("runner_claim_wait", map[string]any{"pending_runs": count, "runner_slots": used, "oldest_wait_ms": oldest.Milliseconds()})
	}
}
