//go:build darwin

package wingd

import (
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
)

type cpuTracker struct {
	membership *familyCustody
	unchanged  bool
	processes  map[int]processCPUReading
	readAt     time.Time
	exits      []commandExit
	previous   cpu.TimesStat
	cores      float64
}

func (c *cpuTracker) busyCores(totalCores float64) (float64, bool) {
	times, err := cpu.Times(false)
	if err != nil || len(times) != 1 {
		*c = cpuTracker{}
		return 0, false
	}
	return c.observe(times[0], totalCores)
}

func (c *cpuTracker) observe(now cpu.TimesStat, totalCores float64) (float64, bool) {
	prior, cores := c.previous, c.cores
	c.previous, c.cores, c.unchanged = now, totalCores, false
	if totalCores <= 0 || cores != totalCores || now.User < prior.User || now.System < prior.System || now.Nice < prior.Nice || now.Idle < prior.Idle {
		return 0, false
	}
	busy := (now.User - prior.User) + (now.System - prior.System) + (now.Nice - prior.Nice)
	total := busy + (now.Idle - prior.Idle)
	if total <= 0 {
		c.unchanged = true
		return 0, false
	}
	return totalCores * busy / total, true
}
