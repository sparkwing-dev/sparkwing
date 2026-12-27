//go:build darwin

package procgroup

import (
	"errors"
	"log/slog"
	"strconv"
	"sync"

	"golang.org/x/sys/unix"
)

var darwinProcessListing = func() ([]unix.KinfoProc, error) {
	return unix.SysctlKinfoProcSlice("kern.proc.all")
}

var (
	nativeFallbackOnce sync.Once
	nativeFallbackLog  = func(err error) {
		slog.Warn("kernel process listing unavailable; falling back to a ps fork per listing", "err", err)
	}
)

func reportNativeFallback(err error) {
	nativeFallbackOnce.Do(func() { nativeFallbackLog(err) })
}

func nativeProcessTable(withSessions bool) ([]Info, bool) {
	rows, err := darwinProcessListing()
	if err != nil {
		reportNativeFallback(err)
		return nil, false
	}
	if len(rows) == 0 {
		reportNativeFallback(errors.New("kernel process listing returned no processes"))
		return nil, false
	}
	processes := make([]Info, 0, len(rows))
	sessions := make(map[int]int)
	for _, process := range rows {
		pid := int(process.Proc.P_pid)
		if pid <= 0 {
			continue
		}
		info := Info{
			PID:   pid,
			Group: int(process.Eproc.Pgid),
			State: darwinProcessState(process.Proc.P_stat),
			Birth: darwinBirthToken(process),
		}
		if withSessions {
			info.Session, err = unix.Getsid(pid)
			if errors.Is(err, unix.ESRCH) {
				// safety: getsid refuses a process from the start of its exit, while the kernel still holds
				// its files, and one already gone may have forked after the snapshot. Both count as
				// exiting until a later listing omits them.
				if info.Terminated() {
					continue
				}
				info.Session, info.Exiting = 0, true
			} else {
				sessions[info.Group] = info.Session
			}
		}
		processes = append(processes, info)
	}
	for i, process := range processes {
		if process.Exiting {
			processes[i].Session = sessions[process.Group]
		}
	}
	return processes, true
}

func darwinProcessState(stat int8) string {
	switch stat {
	case 1:
		return "I"
	case 2:
		return "R"
	case 3:
		return "S"
	case 4:
		return "T"
	case 5:
		return "Z"
	default:
		return "?"
	}
}

func darwinBirthToken(process unix.KinfoProc) string {
	return strconv.FormatInt(process.Proc.P_starttime.Sec, 10) + ":" +
		strconv.FormatInt(int64(process.Proc.P_starttime.Usec), 10)
}
