//go:build linux

package wingd

import (
	"bytes"
	"os"
)

type cpuTracker struct {
	prev  cpuTotals
	seen  bool
	cores int
}

func (c *cpuTracker) sampleCPU(stat *HostStat) {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		c.seen = false
		return
	}
	line, _, _ := bytes.Cut(data, []byte("\n"))
	cur, ok := parseProcStatCPU(string(line))
	cores := bytes.Count(data, []byte("\ncpu"))
	if !ok || cores == 0 {
		c.seen = false
		return
	}
	stat.hostCPUs = float64(cores)
	stat.HasExternalBreakdown = true
	prev, seen := c.prev, c.seen && c.cores == cores
	c.prev, c.seen, c.cores = cur, true, cores
	if !seen {
		return
	}
	stat.BusyCores, stat.CPUMeasured = busyCoresFromTotals(prev, cur, stat.hostCPUs)
}
