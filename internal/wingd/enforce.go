package wingd

import (
	"errors"
	"fmt"
	"strconv"

	"github.com/sparkwing-dev/sparkwing/internal/admission"
	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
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

// safety: a rollback rebuilds every participant from the saved payload, so a staged grant names its ticket, run,
// lease and root by value rather than by connection.
type holderEnforcement struct {
	ticketID string
	runID    string
	lease    admission.LeaseID
	pid      int
	birth    string
}

func (d *Daemon) stageEnforcementLocked(c *conn, runID string, lease admission.LeaseID) {
	ticket := d.admissionTickets[c.ticketID]
	if ticket == nil || ticket.Input.ProcessBirth == "" {
		return
	}
	d.pendingEnforcement = append(d.pendingEnforcement, holderEnforcement{ticketID: c.ticketID, runID: runID, lease: lease, pid: c.pid, birth: ticket.Input.ProcessBirth})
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

// safety: a cancelled or released ticket can keep its lease and connection, so only the ticket's granted
// state on the same lease and root, held by the run's current participant, makes a holder enforceable.
func (d *Daemon) holderStillGrantedLocked(e holderEnforcement) bool {
	ticket := d.admissionTickets[e.ticketID]
	if ticket == nil || !ticket.Active || ticket.LeaseID != e.lease || ticket.Result.State != "granted" || ticket.Result.Grant == nil ||
		ticket.Input.RootPID != e.pid || ticket.Input.ProcessBirth != e.birth {
		return false
	}
	c := ticket.participant
	if c == nil || d.byRun[e.runID] != c || c.role != roleHolder || c.leaseID != e.lease || c.pid != e.pid {
		return false
	}
	_, live := d.ledger.LeaseByID(e.lease)
	return live
}

// safety: state is checked under the lock and the birth read outside it, immediately before acting, so a grant
// released or a root PID reused while this worker waited is skipped. A release or a PID reused between those checks
// and the syscalls can still be affected; closing that needs a process handle, such as a pidfd.
func (d *Daemon) enforceHolderProcess(e holderEnforcement) {
	d.mu.Lock()
	granted := d.holderStillGrantedLocked(e)
	d.mu.Unlock()
	if !granted {
		return
	}
	got, err := d.birthReader()(e.pid)
	if err != nil && !errors.Is(err, procgroup.ErrProcessAbsent) {
		d.cfg.logf("budget enforce: skipped run %s: cannot inspect pid %d: %v", e.runID, e.pid, err)
	}
	if err != nil || got != e.birth {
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
