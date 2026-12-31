package wingd

import (
	"context"
	"fmt"

	"github.com/sparkwing-dev/sparkwing/internal/admission"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func (d *Daemon) firstRunArrival(run string) (uint64, error) {
	first := d.newRunArrivals[run]
	if first != 0 || d.admissionStore == nil {
		return first, nil
	}
	return d.admissionStore.MachineRunArrival(d.admissionContext, run)
}

// safety: a run left without a rank may lose its queued work only when the store confirms it can no longer admit
// work, as after retention deletes it. A live or remote run missing its rank, a conflicting rank, or a failed liveness
// lookup stops startup.
func (d *Daemon) checkStoredRunArrivals() ([]string, error) {
	var lookup []string
	checked := make(map[string]uint64)
	unranked := make(map[string]string)
	for _, w := range d.ledger.Snapshot().Waiters {
		run := admission.SchedulingRunID(wingwire.HolderRef(w.RequestID))
		first, ok := checked[run]
		if !ok {
			var err error
			first, err = d.firstRunArrival(run)
			if err != nil {
				return nil, fmt.Errorf("restore arrival for run %q: %w", run, err)
			}
			checked[run] = first
		}
		if first == 0 && !wingwire.RunID(run).Remote() {
			if _, seen := unranked[run]; !seen {
				unranked[run] = w.RequestID
				lookup = append(lookup, run)
			}
			continue
		}
		if first == 0 || first > d.admissionRevision || first != w.RunArrival {
			return nil, fmt.Errorf("restore waiter %q: run arrival %d conflicts with stored rank %d at revision %d", w.RequestID, w.RunArrival, first, d.admissionRevision)
		}
	}
	if len(lookup) == 0 {
		return nil, nil
	}
	runs, ok := d.cfg.Runs.(localRunPriorityStore)
	if !ok {
		return nil, fmt.Errorf("restore waiter %q: run %q has no stored rank", unranked[lookup[0]], lookup[0])
	}
	ctx, cancel := context.WithTimeout(d.admissionContext, limits.HeartbeatTimeout)
	defer cancel()
	live, err := runs.LiveRunIDs(ctx, lookup)
	if err != nil {
		return nil, fmt.Errorf("restore arrivals of local runs: %w", err)
	}
	var gone []string
	for _, run := range lookup {
		if live[run] {
			return nil, fmt.Errorf("restore waiter %q: live run %q has no stored rank", unranked[run], run)
		}
		gone = append(gone, run)
	}
	return gone, nil
}
