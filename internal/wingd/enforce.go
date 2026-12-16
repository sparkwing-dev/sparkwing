package wingd

import (
	"fmt"
	"strconv"

	"github.com/sparkwing-dev/sparkwing/internal/admission"
)

const cgroupCPUPeriodUS = 100000

const backgroundNice = 10

type cgroupLimiter struct {
	//lint:ignore U1000 used by the Linux implementation
	path string
}

func (d *Daemon) setupEnforcement() {
	if !d.cfg.Budget.Enforcing() || !cgroupSupported {
		return
	}
	cg, err := newCgroupLimiter(d.cfg.ContainerRoot, d.layout.dir, d.budgetCores, d.budgetMemory)
	if err != nil {
		d.cfg.logf("budget enforce: cgroup unavailable, admission cap and per-process limits still apply: %v", err)
		return
	}
	d.cgroup = cg
}

type holderEnforcement struct {
	c     *conn
	runID string
	lease admission.LeaseID
	pid   int
}

// safety: the limiter rewrites the limits of a cgroup that jobs from a previous controller may still be in, so it is
// created only once startup reconciliation has committed; grants committed during startup wait for it here.
func (d *Daemon) startEnforcement() {
	d.setupEnforcement()
	d.mu.Lock()
	defer d.mu.Unlock()
	d.enforcementStarted = true
	d.startCommittedEnforcementLocked()
}

func (d *Daemon) startCommittedEnforcementLocked() {
	if !d.enforcementStarted {
		return
	}
	pending := d.pendingEnforcement
	d.pendingEnforcement = nil
	for _, e := range pending {
		if d.enforceLater != nil {
			d.enforceLater(func() { d.enforceHolderProcess(e) })
			continue
		}
		go d.enforceHolderProcess(e)
	}
}

// safety: an evicted, cancelled or released ticket can keep its lease and connection, so only the ticket's granted
// state on the same lease, connection and root PID makes a holder enforceable.
func (d *Daemon) enforcedBirthLocked(e holderEnforcement) (string, bool) {
	c := d.byRun[e.runID]
	if c != e.c || c.role != roleHolder || c.leaseID != e.lease || c.pid != e.pid {
		return "", false
	}
	ticket := d.admissionTickets[c.ticketID]
	if ticket == nil || ticket.participant != c || !ticket.Active || ticket.LeaseID != e.lease ||
		ticket.Result.State != "granted" || ticket.Result.Grant == nil || ticket.Input.RootPID != e.pid || ticket.Input.ProcessBirth == "" {
		return "", false
	}
	if _, live := d.ledger.LeaseByID(e.lease); !live {
		return "", false
	}
	return ticket.Input.ProcessBirth, true
}

// safety: state is checked under the lock and the birth read outside it, immediately before acting, so a grant
// released or a root PID reused while this worker waited is skipped. A PID reused between the birth read and the
// syscalls can still be affected; closing that needs a process handle, such as a pidfd.
func (d *Daemon) enforceHolderProcess(e holderEnforcement) {
	d.mu.Lock()
	want, live := d.enforcedBirthLocked(e)
	d.mu.Unlock()
	if !live {
		return
	}
	if got, err := d.birthReader()(e.pid); err != nil || got != want {
		return
	}
	if d.enforceHolder != nil {
		d.enforceHolder(e.pid, e.runID)
		return
	}
	if d.cgroup != nil {
		if err := d.cgroup.join(e.pid); err != nil {
			d.cfg.logf("budget enforce: cgroup join run %s pid %d: %v", e.runID, e.pid, err)
		}
	}
	if err := backgroundProcess(e.pid); err != nil {
		d.cfg.logf("budget enforce: background run %s pid %d: %v", e.runID, e.pid, err)
	}
}

func cpuMaxLine(cores float64) string {
	if cores <= 0 {
		return "max " + strconv.Itoa(cgroupCPUPeriodUS)
	}
	quota := int64(cores * float64(cgroupCPUPeriodUS))
	if quota < 1 {
		quota = 1
	}
	return fmt.Sprintf("%d %d", quota, cgroupCPUPeriodUS)
}

func memMaxLine(b uint64) string {
	if b == 0 {
		return "max"
	}
	return strconv.FormatUint(b, 10)
}
