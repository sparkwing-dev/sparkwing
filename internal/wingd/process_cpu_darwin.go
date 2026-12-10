package wingd

import (
	"fmt"
	"sync"
	"time"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

// safety: The kernel expects the rusage_info_v0 layout from sys/resource.h.
type rusageInfoV0 struct {
	UUID                                          [16]byte
	User, System                                  uint64
	PackageIdleWakeups, InterruptWakeups, PageIns uint64
	Wired, Resident, Footprint                    uint64
	Start, Exit                                   uint64
}

type darwinCPUClock struct {
	usage        func(int32, int32, *rusageInfoV0) int32
	now          func() uint64
	nanosPerTick float64
}

var loadDarwinCPUClock = sync.OnceValues(func() (darwinCPUClock, error) {
	var clock darwinCPUClock
	var timebase func(*[2]uint32) int32
	for _, binding := range []struct {
		name string
		fn   any
	}{{"proc_pid_rusage", &clock.usage}, {"mach_absolute_time", &clock.now}, {"mach_timebase_info", &timebase}} {
		addr, err := purego.Dlsym(purego.RTLD_DEFAULT, binding.name)
		if err != nil {
			return clock, err
		}
		purego.RegisterFunc(binding.fn, addr)
	}
	var ratio [2]uint32
	if timebase(&ratio) != 0 || ratio[0] == 0 || ratio[1] == 0 {
		return clock, fmt.Errorf("invalid Mach timebase %v", ratio)
	}
	clock.nanosPerTick = float64(ratio[0]) / float64(ratio[1])
	return clock, nil
})

func (clock darwinCPUClock) seconds(usage rusageInfoV0) float64 {
	return (float64(usage.User) + float64(usage.System)) * clock.nanosPerTick / float64(time.Second)
}

func readCommandExit(pid int, token string) (commandExit, error) {
	proc, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return commandExit{}, err
	}
	birth := proc.Proc.P_starttime
	if fmt.Sprintf("%d:%d", birth.Sec, birth.Usec) != token {
		return commandExit{}, fmt.Errorf("command PID %d changed identity", pid)
	}
	clock, err := loadDarwinCPUClock()
	if err != nil {
		return commandExit{}, err
	}
	var info rusageInfoV0
	if clock.usage(int32(pid), 0, &info) != 0 || info.Exit == 0 {
		return commandExit{}, fmt.Errorf("exit CPU unavailable for PID %d", pid)
	}
	current, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || current.Proc.P_starttime != birth {
		return commandExit{}, fmt.Errorf("command PID %d changed during exit read", pid)
	}
	now := time.Now()
	ticks := clock.now()
	if ticks < info.Exit {
		return commandExit{}, fmt.Errorf("command exit follows the kernel clock")
	}
	return commandExit{PID: pid, Birth: time.Unix(birth.Sec, int64(birth.Usec)*1000), Finished: now.Add(-time.Duration(float64(ticks-info.Exit) * clock.nanosPerTick)), Seconds: clock.seconds(info)}, nil
}
