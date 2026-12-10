//go:build !linux && !windows

package wingd

func (c *cpuTracker) sampleCPU(stat *HostStat) {
	stat.BusyCores, stat.CPUMeasured = c.busyCores(stat.TotalCores)
	stat.HasExternalBreakdown = true
}
