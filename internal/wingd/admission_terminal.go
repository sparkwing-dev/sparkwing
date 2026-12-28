package wingd

import (
	"context"
	"log/slog"

	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

type terminalAdmissionStore interface {
	TerminalRunIDs(context.Context, []string) (map[string]bool, error)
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
		if !ticket.Active || ticket.Result.Cancel != nil {
			continue
		}
		for _, id := range []wingwire.RunID{ticket.Input.Request.RunID.RunID(), wingwire.RunID(ticket.Input.Request.OwnerRunID)} {
			if id != "" && !id.Remote() && !seen[string(id)] {
				ids = append(ids, string(id))
				seen[string(id)] = true
			}
		}
	}
	return ids
}

func (d *Daemon) holdsRun(run string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, ticket := range d.admissionTickets {
		request := ticket.Input.Request
		if (ticket.Active || ticket.MeasurementPID != 0) && (string(request.RunID.RunID()) == run || request.OwnerRunID == run) {
			return true
		}
	}
	return false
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
	targets, waiters := d.terminalAdmissionTargetsLocked(terminal)
	if len(targets) == 0 {
		return nil
	}
	// safety: releasing one run's lease can promote another finished run.
	d.routeLocked(d.ledger.CancelWaiter(waiters...))
	for id := range terminal {
		if err := d.cancelAdmissionTargetsLocked(id, "run cannot admit work", targets[id]); err != nil {
			return d.rollbackAdmissionLocked(err)
		}
	}
	return d.commitAdmissionLocked()
}

func (d *Daemon) terminalAdmissionTargetsLocked(runs map[string]bool) (map[string][]*conn, []string) {
	targets := make(map[string][]*conn)
	var waiters []string
	for _, ticket := range d.admissionTickets {
		if !ticket.Active || ticket.Result.Cancel != nil {
			continue
		}
		run := string(ticket.Input.Request.RunID.RunID())
		if _, terminal := runs[run]; !terminal {
			run = ticket.Input.Request.OwnerRunID
			if !runs[run] {
				continue
			}
		}
		target := ticket.participant
		targets[run] = append(targets[run], target)
		if target.role == roleWaiter {
			waiters = append(waiters, target.runID)
		}
	}
	return targets, waiters
}

// safety: a failed lookup cancels nothing, because the periodic sweep retries it.
func (d *Daemon) startupTerminalRunIDsLocked(ctx context.Context, runs terminalAdmissionStore) map[string]bool {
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
