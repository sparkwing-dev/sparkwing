package wingd

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"time"
)

const (
	runnerSlotsInterval  = 2 * time.Second
	runnerSlotsFreshness = 3 * runnerSlotsInterval
	runnerSlotsHeartbeat = runnerSlotsFreshness - runnerSlotsInterval
)

// RunnerSlots is an observation of the runner's in-process owner semaphore.
type RunnerSlots struct {
	Used     int       `json:"used"`
	Capacity int       `json:"capacity"`
	Sampled  time.Time `json:"sampled_at"`
}

func runnerSlotsPath(home, id string) string {
	return filepath.Join(home, "runners", LocalRunnerServiceName(home, id), "owner-slots.json")
}

// PublishRunnerSlots samples owner slots independently of the claim loop.
func PublishRunnerSlots(ctx context.Context, home, id string, sample func() (int, int)) {
	ticker := time.NewTicker(runnerSlotsInterval)
	defer ticker.Stop()
	heartbeat := time.NewTimer(runnerSlotsHeartbeat)
	defer heartbeat.Stop()
	path := runnerSlotsPath(home, id)
	defer func() {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Debug("could not remove runner slots sample", "err", err)
		}
	}()
	var last RunnerSlots
	heartbeatDue := true
	for {
		used, capacity := sample()
		next := RunnerSlots{Used: used, Capacity: capacity, Sampled: time.Now()}
		if heartbeatDue || next.Used != last.Used || next.Capacity != last.Capacity {
			data, err := json.Marshal(next)
			if err == nil {
				err = replaceAtomicFile(path, data, false)
			}
			if err != nil {
				slog.Debug("could not publish runner slots sample", "err", err)
			} else {
				last = next
				heartbeatDue = false
				heartbeat.Reset(runnerSlotsHeartbeat)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-heartbeat.C:
			heartbeatDue = true
		}
	}
}

// ReadRunnerSlots discards samples that could have outlived the runner.
func ReadRunnerSlots(home, id string, now time.Time) (RunnerSlots, bool) {
	var slots RunnerSlots
	data, err := os.ReadFile(runnerSlotsPath(home, id))
	if err != nil || json.Unmarshal(data, &slots) != nil {
		return slots, false
	}
	age := now.Sub(slots.Sampled)
	return slots, age >= 0 && age <= runnerSlotsFreshness && slots.Capacity > 0 && slots.Used >= 0 && slots.Used <= slots.Capacity
}
