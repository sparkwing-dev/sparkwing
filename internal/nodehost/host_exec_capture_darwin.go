//go:build darwin

package nodehost

import (
	"fmt"
	"os"
	"os/exec"

	"golang.org/x/sys/unix"

	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
)

const darwinProcessZombie = 5

// safety: getsid omits zombies. Only recover identity for a direct child started
// with setsid whose unreaped process record still identifies its original group.
func exitedHostCommandSession(cmd *exec.Cmd) (procgroup.SessionIdentity, bool) {
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setsid || cmd.ProcessState != nil {
		return procgroup.SessionIdentity{}, false
	}
	pid := cmd.Process.Pid
	records, err := unix.SysctlKinfoProcSlice("kern.proc.pid", pid)
	if err != nil || len(records) != 1 {
		return procgroup.SessionIdentity{}, false
	}
	record := records[0]
	started := record.Proc.P_starttime
	if int(record.Proc.P_pid) != pid || int(record.Eproc.Ppid) != os.Getpid() ||
		int(record.Eproc.Pgid) != pid || record.Proc.P_stat != darwinProcessZombie || started.Sec <= 0 {
		return procgroup.SessionIdentity{}, false
	}
	return procgroup.SessionIdentity{LeaderPID: pid, SessionID: pid, BirthToken: fmt.Sprintf("%d:%d", started.Sec, started.Usec)}, true
}
