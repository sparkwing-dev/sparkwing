package admission

import (
	"cmp"
	"fmt"
	"sort"
)

func (l *Ledger) mustHoldInvariants() {
	if err := cmp.Or(l.stateViolation(), l.strandedWaiter()); err != nil {
		panic(fmt.Sprintf("admission: ledger invariant violated: %v", err))
	}
}

func (l *Ledger) stateViolation() error {
	if err := l.hostInvariant(); err != nil {
		return err
	}
	if err := l.leaseInvariants(); err != nil {
		return err
	}
	return l.waiterInvariants()
}

func (l *Ledger) strandedWaiter() error {
	if i := l.nextPromotable(); i >= 0 {
		return fmt.Errorf("waiter %q fits free capacity but is still queued", l.waiters[i].spec.id)
	}
	return nil
}

func (l *Ledger) hostInvariant() error {
	var cores int64
	var memory uint64
	for _, le := range l.leases {
		cores += le.milliCores
		memory += le.memory
	}
	if cores != l.usedMilliCores {
		return fmt.Errorf("used cores %d does not match lease sum %d", l.usedMilliCores, cores)
	}
	if memory != l.usedMemory {
		return fmt.Errorf("used memory %d does not match lease sum %d", l.usedMemory, memory)
	}
	if l.usedMilliCores > l.totalMilliCores && !l.softCoreOvercommit() && !l.burstCoreOvercommit() {
		return fmt.Errorf("granted hard cores %d exceed total %d", l.usedMilliCores, l.totalMilliCores)
	}
	if l.usedMemory > l.totalMemory {
		return fmt.Errorf("granted memory %d exceeds total %d", l.usedMemory, l.totalMemory)
	}
	if l.usedMilliCores < 0 {
		return fmt.Errorf("used cores %d negative", l.usedMilliCores)
	}
	if l.headroomMilliCores < 0 {
		return fmt.Errorf("headroom cores %d negative", l.headroomMilliCores)
	}
	return nil
}

func (l *Ledger) softCoreOvercommit() bool {
	for _, le := range l.leases {
		if le.softCores {
			return true
		}
	}
	return false
}

func (l *Ledger) burstCoreOvercommit() bool {
	return l.burstCoreOvercommitAt(l.totalMilliCores)
}

func (l *Ledger) burstCoreOvercommitAt(total int64) bool {
	limit, err := toMilliCores(l.scheduling.Burst.MaxCores)
	if err != nil {
		return false
	}
	limit = max(limit, l.restoredBurstLimit)
	if limit <= 0 || l.usedMilliCores > total+limit {
		return false
	}
	bursts := 0
	for _, lease := range l.leases {
		if lease.burstCores {
			bursts++
		}
	}
	return bursts == 1
}

func (l *Ledger) leaseInvariants() error {
	seenSeq := make(map[uint64]bool, len(l.leases))
	for _, id := range l.sortedLeaseIDs() {
		le := l.leases[id]
		if le.id != id {
			return fmt.Errorf("lease %s indexed under %s", le.id, id)
		}
		if le.seq == 0 || le.seq > l.leaseSeq {
			return fmt.Errorf("lease %s seq %d outside counter %d", id, le.seq, l.leaseSeq)
		}
		if err := l.ownerRankInvariant(le.ownerID, le.ownerAdmit, le.admit, "lease "+string(id)); err != nil {
			return err
		}
		if seenSeq[le.seq] {
			return fmt.Errorf("lease %s reuses seq %d", id, le.seq)
		}
		seenSeq[le.seq] = true
		if l.tokens[le.token] != id {
			return fmt.Errorf("lease %s token not indexed", id)
		}
		if l.leaseOf[le.requestID] != id {
			return fmt.Errorf("holder %q of lease %s not indexed", le.requestID, id)
		}
	}
	if len(l.leaseOf) != len(l.leases) {
		return fmt.Errorf("holder index has %d entries for %d leases", len(l.leaseOf), len(l.leases))
	}
	if len(l.tokens) != len(l.leases) {
		return fmt.Errorf("token index has %d entries for %d leases", len(l.tokens), len(l.leases))
	}
	return nil
}

func (l *Ledger) waiterInvariants() error {
	seen := make(map[string]bool, len(l.waiters))
	for i, w := range l.waiters {
		if i > 0 && !l.waiterLess(l.waiters[i-1], w) {
			return fmt.Errorf("waiter %q is out of priority order", w.spec.id)
		}
		if w.arrival > l.arrivalSeq {
			return fmt.Errorf("waiter %q arrival %d outside counter %d", w.spec.id, w.arrival, l.arrivalSeq)
		}
		if err := l.ownerRankInvariant(w.spec.ownerID, w.spec.ownerAdmit, w.spec.admit, "waiter "+w.spec.id); err != nil {
			return err
		}
		if want, ok := l.overrideForSpec(w.spec); ok && w.spec.priority != want {
			return fmt.Errorf("waiter %q sits at priority %d against its recorded override %d", w.spec.id, w.spec.priority, want)
		}
		if seen[w.spec.id] {
			return fmt.Errorf("participant %q waits twice", w.spec.id)
		}
		seen[w.spec.id] = true
		if _, holds := l.leaseOf[w.spec.id]; holds {
			return fmt.Errorf("participant %q both holds and waits", w.spec.id)
		}
	}
	return nil
}

func (l *Ledger) ownerRankInvariant(ownerID string, ownerAdmit, admit uint64, subject string) error {
	if ownerAdmit == 0 || ownerAdmit > admit || ownerAdmit > l.admitSeq {
		return fmt.Errorf("%s owner admission %d outside participant admission %d and counter %d",
			subject, ownerAdmit, admit, l.admitSeq)
	}
	if ownerID == "" {
		if ownerAdmit != admit {
			return fmt.Errorf("%s ownerless admission %d differs from participant admission %d", subject, ownerAdmit, admit)
		}
		return nil
	}
	if ownerLeaseID, ok := l.leaseOf[ownerID]; ok && l.leases[ownerLeaseID].admit != ownerAdmit {
		return fmt.Errorf("%s owner admission %d differs from live owner %q admission %d",
			subject, ownerAdmit, ownerID, l.leases[ownerLeaseID].admit)
	}
	return nil
}

func (l *Ledger) sortedLeaseIDs() []LeaseID {
	byID := make([]*lease, 0, len(l.leases))
	for _, le := range l.leases {
		byID = append(byID, le)
	}
	sort.Slice(byID, func(i, j int) bool { return byID[i].seq < byID[j].seq })
	ids := make([]LeaseID, len(byID))
	for i, le := range byID {
		ids[i] = le.id
	}
	return ids
}
