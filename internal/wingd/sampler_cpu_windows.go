//go:build windows

package wingd

import (
	"unsafe"

	"github.com/shirou/gopsutil/v4/cpu"
	"golang.org/x/sys/windows"
)

var getSystemTimes = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetSystemTimes")

type cpuTracker struct {
	prev  cpuTotals
	seen  bool
	cores uint32
}

func (c *cpuTracker) sampleCPU(stat *HostStat) {
	const allGroups = 0xffff
	cores := windows.GetActiveProcessorCount(allGroups)
	cur, ok := windowsCPUTotals(cores)
	if !ok {
		c.seen = false
		return
	}
	stat.hostCPUs = float64(cores)
	stat.HasExternalBreakdown = true
	previous, seen := c.prev, c.seen && c.cores == cores
	c.prev, c.seen, c.cores = cur, true, cores
	if !seen {
		return
	}
	stat.BusyCores, stat.CPUMeasured = busyCoresFromTotals(previous, cur, stat.hostCPUs)
}

func windowsCPUTotals(cores uint32) (cpuTotals, bool) {
	if cores == 0 {
		return cpuTotals{}, false
	}
	// safety: GetSystemTimes covers only the calling processor group on larger hosts.
	if cores > 64 {
		times, err := cpu.Times(true)
		if err != nil || len(times) != int(cores) {
			return cpuTotals{}, false
		}
		var total cpuTotals
		for _, t := range times {
			total.busy += t.User + t.System
			total.total += t.User + t.System + t.Idle
		}
		return total, true
	}
	var idle, kernel, user windows.Filetime
	result, _, _ := getSystemTimes.Call(
		uintptr(unsafe.Pointer(&idle)),
		uintptr(unsafe.Pointer(&kernel)),
		uintptr(unsafe.Pointer(&user)),
	)
	if result == 0 {
		return cpuTotals{}, false
	}
	idleTicks := windowsFiletimeTicks(idle)
	totalTicks := windowsFiletimeTicks(kernel) + windowsFiletimeTicks(user)
	if idleTicks > totalTicks {
		return cpuTotals{}, false
	}
	return cpuTotals{busy: float64(totalTicks - idleTicks), total: float64(totalTicks)}, true
}
