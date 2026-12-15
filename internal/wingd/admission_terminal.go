package wingd

import (
	"context"
	"log/slog"

	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

type terminalAdmissionStore interface {
	TerminalRunIDs(context.Context, []string) ([]string, error)
}

func (d *Daemon) sweepTerminalAdmission(ctx context.Context) error {
	runs, ok := d.cfg.Runs.(terminalAdmissionStore)
	if !ok {
		return nil
	}

	d.mu.Lock()
	ids := d.activeAdmissionRunIDsLocked()
	d.mu.Unlock()
	return d.reconcileTerminalAdmission(ctx, runs, ids)
}

func (d *Daemon) activeAdmissionRunIDsLocked() []string {
	seen := make(map[string]bool)
	var ids []string
	for _, ticket := range d.admissionTickets {
		id := ticket.Input.Request.RunID.RunID()
		if ticket.Active && ticket.Result.Cancel == nil && id != "" && !id.Remote() && !seen[string(id)] {
			ids = append(ids, string(id))
			seen[string(id)] = true
		}
	}
	return ids
}

func (d *Daemon) reconcileTerminalAdmission(ctx context.Context, runs terminalAdmissionStore, ids []string) error {
	if len(ids) == 0 {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, limits.HeartbeatTimeout)
	defer cancel()
	terminal, err := runs.TerminalRunIDs(ctx, ids)
	if err != nil || len(terminal) == 0 {
		return err
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	// safety: releasing one run's lease can promote another finished run.
	d.routeLocked(d.ledger.CancelWaiter(d.exactRunWaitersLocked(terminal)...))
	for _, id := range terminal {
		if err := d.cancelExactRunAdmissionLocked(id); err != nil {
			return d.rollbackAdmissionLocked(err)
		}
	}
	return d.commitAdmissionLocked()
}

func (d *Daemon) cancelExactRunAdmissionLocked(id string) error {
	return d.cancelAdmissionTargetsLocked(id, "run cannot admit work", d.exactRunConnsLocked(id))
}

func (d *Daemon) exactRunConnsLocked(id string) []*conn {
	var targets []*conn
	for _, target := range d.runConnsLocked(id) {
		if string(wingwire.HolderRef(target.runID).RunID()) == id {
			targets = append(targets, target)
		}
	}
	return targets
}

// safety: withdraw exactly the waiters cancelExactRunAdmissionLocked cancels, so ledger and tickets agree.
func (d *Daemon) exactRunWaitersLocked(runs []string) []string {
	var waiters []string
	for _, run := range runs {
		for _, target := range d.exactRunConnsLocked(run) {
			if ticket := d.admissionTickets[target.ticketID]; target.role == roleWaiter && ticket != nil && ticket.Active {
				waiters = append(waiters, target.runID)
			}
		}
	}
	return waiters
}

// safety: a failed lookup cancels nothing, because the periodic sweep retries it.
func (d *Daemon) startupTerminalRunIDsLocked(ctx context.Context, runs terminalAdmissionStore) []string {
	ctx, cancel := context.WithTimeout(ctx, limits.HeartbeatTimeout)
	defer cancel()
	ids := d.activeAdmissionRunIDsLocked()
	if len(ids) == 0 {
		return nil
	}
	terminal, err := runs.TerminalRunIDs(ctx, ids)
	if err != nil {
		const message = "startup terminal admission lookup failed; periodic sweep will retry"
		if d.cfg.Logf != nil {
			d.cfg.logf("%s: %v", message, err)
		} else {
			slog.Warn(message, "error", err)
		}
		return nil
	}
	return terminal
}
