package wingd

import (
	"fmt"

	"github.com/sparkwing-dev/sparkwing/internal/admission"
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

func (d *Daemon) checkStoredRunArrivals() error {
	checked := make(map[string]uint64)
	for _, w := range d.ledger.Snapshot().Waiters {
		run := admission.SchedulingRunID(wingwire.HolderRef(w.RequestID))
		first := checked[run]
		if first == 0 {
			var err error
			first, err = d.firstRunArrival(run)
			if err != nil {
				return fmt.Errorf("restore arrival for run %q: %w", run, err)
			}
			checked[run] = first
		}
		if first == 0 || first > d.admissionRevision || first != w.RunArrival {
			return fmt.Errorf("restore waiter %q: run arrival %d conflicts with stored rank %d at revision %d", w.RequestID, w.RunArrival, first, d.admissionRevision)
		}
	}
	return nil
}
