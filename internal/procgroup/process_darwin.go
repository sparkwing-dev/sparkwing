//go:build darwin

package procgroup

import (
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"
)

var darwinProcessListing = func() ([]byte, error) {
	return unix.SysctlRaw("kern.proc.all")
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

// safety: under heavy fork load 77 of 2,770 listings failed this way, never more than
// twice in a row, so ten rereads leave a wide margin and still end.
const maxGrownTableRereads = 10

func nativeProcessTable(withSessions bool) ([]Info, bool) {
	raw, err := darwinProcessListing()
	// safety: the kernel answers ENOMEM when the table grew between sizing the
	// buffer and filling it; the ps fallback cannot see exiting processes.
	for reread := 0; reread < maxGrownTableRereads && errors.Is(err, unix.ENOMEM); reread++ {
		raw, err = darwinProcessListing()
	}
	if err != nil {
		reportNativeFallback(err)
		return nil, false
	}
	size := int(unsafe.Sizeof(unix.KinfoProc{}))
	if len(raw) < size {
		reportNativeFallback(fmt.Errorf("kernel process listing returned %d bytes, short of one %d-byte record", len(raw), size))
		return nil, false
	}
	processes := make([]Info, 0, len(raw)/size)
	sessions := make(map[int]int)
	for start := 0; start+size <= len(raw); start += size {
		// #nosec G103 -- decodes a fixed-size kernel struct from a bounds-checked buffer
		process := *(*unix.KinfoProc)(unsafe.Pointer(&raw[start]))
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
				// safety: getsid refuses a process as soon as its exit begins, while the
				// kernel still holds its files and locks; only a zombie has released them.
				birth, err := processSessionBirth(pid, true)
				if errors.Is(err, ErrProcessAbsent) || err == nil && birth != info.Birth {
					continue
				}
				if err != nil {
					reportNativeFallback(err)
					return nil, false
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
