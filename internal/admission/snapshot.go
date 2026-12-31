package admission

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

type Snapshot struct {
	TotalMilliCores     int64            `json:"total_milli_cores"`
	TotalMemoryBytes    uint64           `json:"total_memory_bytes"`
	HeadroomMilliCores  int64            `json:"headroom_milli_cores"`
	HeadroomMemoryBytes uint64           `json:"headroom_memory_bytes"`
	LeaseSeq            uint64           `json:"lease_seq"`
	ArrivalSeq          uint64           `json:"arrival_seq"`
	AdmitSeq            uint64           `json:"admit_seq,omitempty"`
	EventSeq            uint64           `json:"event_seq"`
	Scheduling          SchedulingPolicy `json:"scheduling,omitempty"`
	BurstMilliCores     int64            `json:"burst_milli_cores,omitempty"`
	Leases              []LeaseState     `json:"leases,omitempty"`
	Waiters             []WaiterState    `json:"waiters,omitempty"`
	// PriorityOverrides retains operator ranking for participants submitted after restore.
	PriorityOverrides     map[string]int `json:"priority_overrides,omitempty"`
	RetainedRunPriorities []string       `json:"retained_run_priorities,omitempty"`
	// RetiredSemaphores is what releases that arbitrated semaphores here stored for them.
	RetiredSemaphores json.RawMessage `json:"semaphores,omitempty"`
}

type LeaseState struct {
	Seq         uint64  `json:"seq"`
	Admit       uint64  `json:"admit,omitempty"`
	OwnerID     string  `json:"owner_id,omitempty"`
	OwnerAdmit  uint64  `json:"owner_admit,omitempty"`
	ID          LeaseID `json:"id"`
	Token       string  `json:"token"`
	RequestID   string  `json:"request_id"`
	MilliCores  int64   `json:"milli_cores"`
	SoftCores   bool    `json:"soft_cores,omitempty"`
	StrictCores bool    `json:"strict_cores,omitempty"`
	BurstCores  bool    `json:"burst_cores,omitempty"`
	MemoryBytes uint64  `json:"memory_bytes"`
}

type WaiterState struct {
	RunArrival      uint64        `json:"run_arrival,omitempty"`
	Arrival         uint64        `json:"arrival"`
	Admit           uint64        `json:"admit,omitempty"`
	OwnerID         string        `json:"owner_id,omitempty"`
	OwnerAdmit      uint64        `json:"owner_admit,omitempty"`
	BackfillCount   uint64        `json:"backfill_count,omitempty"`
	BackfillDelayMS int64         `json:"backfill_delay_ms,omitempty"`
	RequestID       string        `json:"request_id"`
	Priority        int           `json:"priority,omitempty"`
	Class           WorkloadClass `json:"class,omitempty"`
	ExpectedP99MS   int64         `json:"expected_p99_ms,omitempty"`
	Rank            int64         `json:"rank,omitempty"`
	RankYielded     uint64        `json:"rank_yielded,omitempty"`
	MilliCores      int64         `json:"milli_cores"`
	SoftCores       bool          `json:"soft_cores,omitempty"`
	StrictCores     bool          `json:"strict_cores,omitempty"`
	BurstCores      bool          `json:"burst_cores,omitempty"`
	MemoryBytes     uint64        `json:"memory_bytes"`
	// RetiredClaims marks a waiter of a release that arbitrated semaphores here.
	RetiredClaims json.RawMessage `json:"claims,omitempty"`
}

func (l *Ledger) Snapshot() Snapshot {
	l.mu.Lock()
	defer l.mu.Unlock()

	snap := Snapshot{
		TotalMilliCores:     l.totalMilliCores,
		TotalMemoryBytes:    l.totalMemory,
		HeadroomMilliCores:  l.headroomMilliCores,
		HeadroomMemoryBytes: l.headroomMemory,
		LeaseSeq:            l.leaseSeq,
		ArrivalSeq:          l.arrivalSeq,
		AdmitSeq:            l.admitSeq,
		EventSeq:            l.eventSeq,
		Scheduling:          cloneSchedulingPolicy(l.scheduling),
	}
	if burst, err := toMilliCores(l.scheduling.Burst.MaxCores); err == nil {
		snap.BurstMilliCores = max(burst, l.restoredBurstLimit)
	}
	if len(l.priorityOverrides) > 0 {
		snap.PriorityOverrides = make(map[string]int, len(l.priorityOverrides))
		for runID, p := range l.priorityOverrides {
			snap.PriorityOverrides[runID] = p
		}
	}
	for id := range l.retainedPriorities {
		snap.RetainedRunPriorities = append(snap.RetainedRunPriorities, id)
	}
	sort.Strings(snap.RetainedRunPriorities)
	for _, id := range l.sortedLeaseIDs() {
		le := l.leases[id]
		snap.Leases = append(snap.Leases, LeaseState{
			Seq:         le.seq,
			Admit:       le.admit,
			OwnerID:     le.ownerID,
			OwnerAdmit:  le.ownerAdmit,
			ID:          le.id,
			Token:       le.token,
			RequestID:   le.requestID,
			MilliCores:  le.milliCores,
			SoftCores:   le.softCores,
			StrictCores: le.strictCores,
			BurstCores:  le.burstCores,
			MemoryBytes: le.memory,
		})
	}
	for _, w := range l.waiters {
		snap.Waiters = append(snap.Waiters, WaiterState{
			Arrival:         w.arrival,
			RunArrival:      w.spec.runArrival,
			Admit:           w.spec.admit,
			OwnerID:         w.spec.ownerID,
			OwnerAdmit:      w.spec.ownerAdmit,
			BackfillCount:   w.backfillCount,
			BackfillDelayMS: w.backfillDelayMS,
			RequestID:       w.spec.id,
			Priority:        w.spec.priority,
			Class:           w.spec.class,
			ExpectedP99MS:   w.spec.expectedP99MS,
			Rank:            w.spec.rank,
			RankYielded:     w.yielded,
			MilliCores:      w.spec.milliCores,
			SoftCores:       w.spec.softCores,
			StrictCores:     w.spec.strictCores,
			BurstCores:      w.spec.burstCores,
			MemoryBytes:     w.spec.memory,
		})
	}
	return snap
}

// Restore rebuilds the ledger a snapshot describes. It drops a waiter that a
// release arbitrating semaphores here queued for one, because granting it would
// ignore the limit it asked for. Whatever a retired semaphore alone held back
// starts at the caller's next [Ledger.CancelWaiter] or [Ledger.ResizeTotals].
func Restore(snap Snapshot, tokenGen func() string) (*Ledger, error) {
	if tokenGen == nil {
		tokenGen = randomToken
	}
	if snap.TotalMilliCores < 0 || snap.HeadroomMilliCores < 0 || snap.BurstMilliCores < 0 {
		return nil, fmt.Errorf("%w: negative core capacity", errInvalidSnapshot)
	}
	scheduling := cloneSchedulingPolicy(snap.Scheduling)
	if scheduling.Burst.MaxCores == 0 && snap.BurstMilliCores > 0 {
		scheduling.Burst.MaxCores = float64(snap.BurstMilliCores) / 1000
	}
	l := &Ledger{
		totalMilliCores:    snap.TotalMilliCores,
		totalMemory:        snap.TotalMemoryBytes,
		headroomMilliCores: snap.HeadroomMilliCores,
		headroomMemory:     snap.HeadroomMemoryBytes,
		leases:             map[LeaseID]*lease{},
		tokens:             map[string]LeaseID{},
		leaseOf:            map[string]LeaseID{},
		priorityOverrides:  map[string]int{},
		leaseSeq:           snap.LeaseSeq,
		arrivalSeq:         snap.ArrivalSeq,
		admitSeq:           snap.AdmitSeq,
		eventSeq:           snap.EventSeq,
		tokenGen:           tokenGen,
		restoredBurstLimit: snap.BurstMilliCores,
		scheduling:         scheduling,
	}
	for runID, p := range snap.PriorityOverrides {
		if runID == "" {
			return nil, fmt.Errorf("%w: priority override with an empty run id", errInvalidSnapshot)
		}
		l.priorityOverrides[runID] = p
	}
	if len(snap.RetainedRunPriorities) > 0 {
		l.retainedPriorities = make(map[string]bool, len(snap.RetainedRunPriorities))
	}
	for _, id := range snap.RetainedRunPriorities {
		if _, ok := l.priorityOverrides[id]; !ok {
			return nil, fmt.Errorf("%w: retained run %q has no priority override", errInvalidSnapshot, id)
		}
		l.retainedPriorities[id] = true
	}
	for _, ls := range snap.Leases {
		if err := l.restoreLease(ls); err != nil {
			return nil, err
		}
	}
	retired := len(snap.RetiredSemaphores) > 0
	for _, ws := range snap.Waiters {
		if len(ws.RetiredClaims) > 0 {
			retired = true
			continue
		}
		if err := l.restoreWaiter(ws); err != nil {
			return nil, err
		}
	}
	err := l.stateViolation()
	if err == nil && !retired {
		err = l.strandedWaiter()
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errInvalidSnapshot, err)
	}
	return l, nil
}

// RestoreRunArrivals upgrades active waiters from a snapshot predating machine run ranks.
func (l *Ledger) RestoreRunArrivals(first map[string]uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, w := range l.waiters {
		if rank := first[SchedulingRunID(wingwire.HolderRef(w.spec.id))]; rank != 0 {
			w.spec.runArrival = rank
		}
	}
	l.sortWaiters()
}

func (l *Ledger) restoreLease(ls LeaseState) error {
	if ls.ID == "" || ls.Token == "" || ls.RequestID == "" {
		return fmt.Errorf("%w: lease %q with empty id, token, or request id", errInvalidSnapshot, ls.ID)
	}
	if _, dup := l.leases[ls.ID]; dup {
		return fmt.Errorf("%w: duplicate lease %s", errInvalidSnapshot, ls.ID)
	}
	if _, dup := l.tokens[ls.Token]; dup {
		return fmt.Errorf("%w: duplicate token on lease %s", errInvalidSnapshot, ls.ID)
	}
	if ls.MilliCores < 0 {
		return fmt.Errorf("%w: lease %s negative cores", errInvalidSnapshot, ls.ID)
	}
	if err := validateStoredOwnerRank(ls.OwnerID, ls.OwnerAdmit, ls.Admit, l.admitSeq, "lease "+string(ls.ID)); err != nil {
		return err
	}
	if _, dup := l.leaseOf[ls.RequestID]; dup {
		return fmt.Errorf("%w: holder %q appears twice", errInvalidSnapshot, ls.RequestID)
	}
	le := &lease{
		seq:         ls.Seq,
		admit:       ls.Admit,
		ownerID:     ls.OwnerID,
		ownerAdmit:  ls.OwnerAdmit,
		id:          ls.ID,
		token:       ls.Token,
		requestID:   ls.RequestID,
		milliCores:  ls.MilliCores,
		softCores:   ls.SoftCores,
		strictCores: ls.StrictCores,
		burstCores:  ls.BurstCores,
		memory:      ls.MemoryBytes,
	}
	l.leases[ls.ID] = le
	l.tokens[ls.Token] = ls.ID
	l.leaseOf[ls.RequestID] = ls.ID
	l.usedMilliCores += ls.MilliCores
	l.usedMemory += ls.MemoryBytes
	return nil
}

func (l *Ledger) restoreWaiter(ws WaiterState) error {
	if ws.RequestID == "" {
		return fmt.Errorf("%w: waiter with empty request id", errInvalidSnapshot)
	}
	if ws.MilliCores < 0 || ws.MilliCores > l.totalMilliCores {
		return fmt.Errorf("%w: waiter %q cores %d outside total %d", errInvalidSnapshot, ws.RequestID, ws.MilliCores, l.totalMilliCores)
	}
	if ws.MemoryBytes > l.totalMemory {
		return fmt.Errorf("%w: waiter %q memory %d outside total %d", errInvalidSnapshot, ws.RequestID, ws.MemoryBytes, l.totalMemory)
	}
	if err := validateStoredOwnerRank(ws.OwnerID, ws.OwnerAdmit, ws.Admit, l.admitSeq, "waiter "+ws.RequestID); err != nil {
		return err
	}
	if ws.RunArrival == 0 {
		ws.RunArrival = ws.OwnerAdmit
	}
	l.waiters = append(l.waiters, &waiter{
		arrival:         ws.Arrival,
		backfillCount:   ws.BackfillCount,
		backfillDelayMS: ws.BackfillDelayMS,
		yielded:         ws.RankYielded,
		spec: spec{
			id:            ws.RequestID,
			runArrival:    ws.RunArrival,
			admit:         ws.Admit,
			ownerID:       ws.OwnerID,
			ownerAdmit:    ws.OwnerAdmit,
			priority:      ws.Priority,
			class:         normalizeClass(ws.Class),
			expectedP99MS: max(ws.ExpectedP99MS, 0),
			rank:          max(ws.Rank, 0),
			milliCores:    ws.MilliCores,
			softCores:     ws.SoftCores,
			strictCores:   ws.StrictCores,
			burstCores:    ws.BurstCores,
			memory:        ws.MemoryBytes,
		},
	})
	return nil
}

func validateStoredOwnerRank(ownerID string, ownerAdmit, admit, admitSeq uint64, subject string) error {
	if ownerAdmit == 0 {
		return fmt.Errorf("%w: %s has no owner admission", errInvalidSnapshot, subject)
	}
	if ownerAdmit > admit || ownerAdmit > admitSeq {
		return fmt.Errorf("%w: %s owner admission %d outside participant admission %d and counter %d",
			errInvalidSnapshot, subject, ownerAdmit, admit, admitSeq)
	}
	if ownerID == "" && ownerAdmit != admit {
		return fmt.Errorf("%w: %s ownerless admission %d differs from participant admission %d",
			errInvalidSnapshot, subject, ownerAdmit, admit)
	}
	return nil
}
