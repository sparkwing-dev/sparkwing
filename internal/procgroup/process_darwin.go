//go:build darwin

package procgroup

import (
	"errors"
	"strconv"

	"golang.org/x/sys/unix"
)

var darwinProcessListing = func() ([]unix.KinfoProc, error) {
	return unix.SysctlKinfoProcSlice("kern.proc.all")
}

func processTable(withSessions bool) ([]Info, error) {
	rows, err := darwinProcessListing()
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errors.New("kernel process listing returned no processes")
	}
	processes := make([]Info, 0, len(rows))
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
		if withSessions && !info.readSession() {
			continue
		}
		processes = append(processes, info)
	}
	return processes, nil
}

func (p *Info) readSession() (running bool) {
	session, err := unix.Getsid(p.PID)
	if !errors.Is(err, unix.ESRCH) {
		p.Session = session
		return true
	}
	// safety: getsid refuses a process from the start of its exit, while the kernel still holds
	// its files, and one already gone may have forked after the snapshot. Both count as
	// exiting until a later listing omits them.
	p.Session, p.Exiting = 0, true
	return !p.Terminated()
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
