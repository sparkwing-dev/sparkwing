package wingd

import (
	"context"
	"fmt"

	"github.com/sparkwing-dev/sparkwing/internal/admission"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func (d *Daemon) restoreLegacyRunArrivals(snap admission.Snapshot) {
	first := make(map[string]uint64)
	record := func(holder string, admit uint64) {
		run := admission.SchedulingRunID(wingwire.HolderRef(holder))
		if run != "" && admit > 0 && (first[run] == 0 || admit < first[run]) {
			first[run] = admit
		}
	}
	for _, held := range snap.Leases {
		record(held.RequestID, held.Admit)
	}
	for _, waiting := range snap.Waiters {
		record(waiting.RequestID, waiting.Admit)
	}
	d.ledger.RestoreRunArrivals(first)
	d.newRunArrivals = first
	d.admissionRevision = max(d.admissionRevision, snap.AdmitSeq)
}

func (d *Daemon) firstRunArrival(run string) (uint64, error) {
	first := d.newRunArrivals[run]
	if first != 0 || d.admissionStore == nil {
		return first, nil
	}
	return d.admissionStore.MachineRunArrival(d.admissionContext, run)
}

// safety: a missing rank is an ended run only when the store confirms it, as after retention deletes the run;
// a live or remote run missing its rank, or a conflicting rank, stops startup.
func (d *Daemon) checkStoredRunArrivals() ([]string, error) {
	checked := make(map[string]uint64)
	unranked := make(map[string]string)
	var gone []string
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
				gone = append(gone, run)
			}
			continue
		}
		if first == 0 || first > d.admissionRevision || first != w.RunArrival {
			return nil, fmt.Errorf("restore waiter %q: run arrival %d conflicts with stored rank %d at revision %d", w.RequestID, w.RunArrival, first, d.admissionRevision)
		}
	}
	if len(gone) == 0 {
		return nil, nil
	}
	runs, ok := d.cfg.Runs.(localRunPriorityStore)
	if !ok {
		return nil, fmt.Errorf("restore waiter %q: run %q has no stored rank", unranked[gone[0]], gone[0])
	}
	ctx, cancel := context.WithTimeout(d.admissionContext, limits.HeartbeatTimeout)
	defer cancel()
	live, err := runs.LiveRunIDs(ctx, gone)
	if err != nil {
		return nil, fmt.Errorf("restore arrivals of unranked runs: %w", err)
	}
	for _, run := range gone {
		if live[run] {
			return nil, fmt.Errorf("restore waiter %q: live run %q has no stored rank", unranked[run], run)
		}
	}
	return gone, nil
}
