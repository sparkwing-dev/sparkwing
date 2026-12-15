package wingd

import (
	"context"
	"fmt"
	"slices"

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

// safety: a run left without a rank, or one about to receive a seeded rank on the first upgrade, may lose its queued
// work only when the store confirms it can no longer admit work, as after retention deletes it. A live or remote run
// missing its rank, a conflicting rank, or a failed liveness lookup stops startup.
func (d *Daemon) checkStoredRunArrivals() ([]string, error) {
	var lookup []string
	for run := range d.newRunArrivals {
		if !wingwire.RunID(run).Remote() {
			lookup = append(lookup, run)
		}
	}
	slices.Sort(lookup)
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
		for _, run := range lookup {
			if waiter, missing := unranked[run]; missing {
				return nil, fmt.Errorf("restore waiter %q: run %q has no stored rank", waiter, run)
			}
		}
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(d.admissionContext, limits.HeartbeatTimeout)
	defer cancel()
	live, err := runs.LiveRunIDs(ctx, lookup)
	if err != nil {
		return nil, fmt.Errorf("restore arrivals of local runs: %w", err)
	}
	var gone []string
	for _, run := range lookup {
		if !live[run] {
			delete(d.newRunArrivals, run)
			gone = append(gone, run)
		} else if waiter, missing := unranked[run]; missing {
			return nil, fmt.Errorf("restore waiter %q: live run %q has no stored rank", waiter, run)
		}
	}
	return gone, nil
}
