//go:build darwin

package wingd

import (
	"testing"

	"github.com/shirou/gopsutil/v4/cpu"
)

func TestHostCPUTickIntervals(t *testing.T) {
	var tracker cpuTracker
	for _, step := range []struct {
		name               string
		user, system, idle float64
		cores, busy        float64
		measured           bool
	}{
		{"baseline", 100, 100, 100, 8, 0, false},
		{"two busy logical processors", 105, 105, 130, 8, 2, true},
		{"idle", 105, 105, 140, 8, 0, true},
		{"same kernel tick", 105, 105, 140, 8, 0, false},
		{"one counter reset", 0, 500, 150, 8, 0, false},
		{"first complete interval after reset", 10, 500, 160, 8, 4, true},
		{"capacity changed", 20, 500, 160, 16, 0, false},
		{"all logical processors busy", 25, 505, 160, 16, 16, true},
	} {
		busy, measured := tracker.observe(cpu.TimesStat{User: step.user, System: step.system, Idle: step.idle}, step.cores)
		if busy != step.busy || measured != step.measured {
			t.Errorf("%s: got (%v, %t), want (%v, %t)", step.name, busy, measured, step.busy, step.measured)
		}
	}
}
