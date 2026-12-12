package wingd

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

const runnerSlotsInterval = 2 * time.Second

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
	defer func() { _ = os.Remove(runnerSlotsPath(home, id)) }()
	for {
		used, capacity := sample()
		data, err := json.Marshal(RunnerSlots{Used: used, Capacity: capacity, Sampled: time.Now()})
		if err == nil {
			_ = writeAtomicFile(runnerSlotsPath(home, id), data)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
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
	return slots, age >= 0 && age <= 3*runnerSlotsInterval && slots.Capacity > 0 && slots.Used >= 0 && slots.Used <= slots.Capacity
}
