package wingd

import (
	"encoding/base64"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/admission"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func stallRecoveryCommand(runID string) string {
	return fmt.Sprintf("sparkwing runs cancel --run %s", runID)
}

// perf: ETA simulation can outlast a health probe on a deep queue. Only the snapshot
// holds d.mu. Concurrent readers share the returned slices; callers must leave them unchanged.
func (d *Daemon) readQueueState() wingwire.QueueState {
	return d.readQueueStateWithEstimator(annotateSemaphoreETA)
}

func (d *Daemon) readQueueStateWithEstimator(estimate func(*wingwire.QueueState, admission.Snapshot)) wingwire.QueueState {
	//nolint:errcheck // The callback always returns a nil error.
	result, _, _ := d.queueStateReads.Do("", func() (any, error) {
		d.mu.Lock()
		qs, snap := d.buildQueueStateLocked()
		d.mu.Unlock()
		if qs.Budget != nil {
			qs.Budget.Enforcement = d.budgetEnforcement(qs.Budget.MachineCores, uint64(qs.Budget.MachineMemoryBytes))
		}
		estimate(&qs, snap)
		return qs, nil
	})
	return result.(wingwire.QueueState)
}

func (d *Daemon) buildQueueStateLocked() (wingwire.QueueState, admission.Snapshot) {
	snap := d.ledger.Snapshot()
	var qs wingwire.QueueState
	qs.AdmissionRevision = d.admissionRevision
	qs.DaemonVersion = d.cfg.Version
	qs.AdmissionMode = string(d.cfg.admissionPolicy().Mode)
	if !d.startedAt.IsZero() {
		qs.DaemonUptimeMS = d.now().Sub(d.startedAt).Milliseconds()
	}

	semHeld := map[string]int{}
	for _, ss := range snap.Semaphores {
		held := 0
		for _, h := range ss.Holds {
			if !h.Superseded {
				held += h.Cost
			}
		}
		semHeld[ss.Key] = held
	}

	capCores := float64(snap.TotalMilliCores) / 1000
	heldCores := float64(snap.Held.MilliCores) / 1000
	capMem := float64(snap.TotalMemoryBytes)
	heldMem := float64(snap.Held.MemoryBytes)
	qs.Resources = append(qs.Resources,
		wingwire.ResourceState{
			Key:            "cores",
			Capacity:       capCores,
			Held:           heldCores,
			Reserved:       d.reservedCores,
			External:       d.externalCores,
			Unresolved:     d.unresolvedCores,
			ExternalSource: coresExternalSource(d.cpuMeasured, d.externalAttributed),
			Available:      float64(snap.Available.MilliCores) / 1000,
		},
		wingwire.ResourceState{
			Key:            "memory",
			Capacity:       capMem,
			Held:           heldMem,
			Reserved:       float64(d.reservedMem),
			External:       float64(d.externalMem),
			ExternalSource: externalSource(d.memMeasured),
			Available:      float64(snap.Available.MemoryBytes),
		},
	)
	if d.headroomInit {
		qs.ExternalSampleAgeMS = d.now().Sub(d.headroomAt).Milliseconds()
	}
	if !d.measuredAt.IsZero() {
		qs.ExternalMeasurementAgeMS = d.now().Sub(d.measuredAt).Milliseconds()
	}
	qs.ExternalAttribution = &wingwire.ExternalAttribution{
		Samples:             d.attribution.samples,
		SamplerUnreadable:   d.attribution.samplerUnreadable,
		RunsWithoutProcess:  d.attribution.runsWithoutProcess,
		RunsAwaitingMeasure: d.attribution.runsAwaitingMeasure,
		RunsProcessGone:     d.attribution.runsProcessGone,
		Attributed:          d.attribution.attributed,
	}
	for _, ss := range snap.Semaphores {
		qs.Resources = append(qs.Resources, wingwire.ResourceState{
			Key:      ss.Key,
			Capacity: float64(effectiveCapacity(ss)),
			Held:     float64(semHeld[ss.Key]),
		})
	}

	now := d.now()
	usages := d.holderProcessUsagesLocked()
	for _, ls := range snap.Leases {
		rowID := queueRowIdentity(ls.RequestID, d.byRun[ls.RequestID])
		charge, recorded := d.leaseCharge[ls.ID]
		if !recorded {
			charge = wingwire.HostResources{Cores: float64(ls.MilliCores) / 1000.0, MemoryBytes: int64(ls.MemoryBytes)}
		}
		h := wingwire.Holder{
			RunID:          rowID.runID,
			ParticipantID:  rowID.participantID,
			DisplayRunID:   rowID.displayRunID,
			Resources:      charge,
			Burst:          ls.BurstCores,
			Semaphores:     claimKeys(ls.Claims),
			ConnectionOnly: !leaseHoldsResources(snap, ls) && charge.Cores == 0 && charge.MemoryBytes == 0,
		}
		if c := d.byRun[ls.RequestID]; c != nil {
			h.Usage = usages[c]
			h.Pipeline = c.pipeline
			h.Repo = c.repo
			if !c.startAt.IsZero() {
				h.ElapsedMS = now.Sub(c.startAt).Milliseconds()
			}
			h.CostSource = c.costSource
			h.CostRationale = d.costRationale(c)
			h.ExpectedDurationMS = c.expectedDurationMS
			h.DriftWarning = c.driftWarning
			h.Origin = c.origin
			if _, unique := usages[c]; unique && len(snap.Waiters) > 0 && d.reportsStall(c, now) {
				h.Stalled = true
				h.Recovery = stallRecoveryCommand(rowID.runID)
			}
			if c.contended {
				h.Contended = true
				h.ContentionReason = c.contentionReason
			}
			if c.holdSampledMS > 0 {
				h.SaturatedShare = float64(c.holdSaturatedMS) / float64(c.holdSampledMS)
			}
		}
		qs.Holders = append(qs.Holders, h)
		qs.Holders = append(qs.Holders, d.attachedChildHoldersLocked(ls, now)...)
	}
	qs.Events = d.events.summary(now)
	if d.containerCores > 0 || d.containerMemory > 0 {
		qs.Container = &wingwire.ContainerLimit{
			Cores:           d.containerCores,
			MemoryBytes:     int64(d.containerMemory),
			HostCores:       d.hostCores,
			HostMemoryBytes: int64(d.hostMemory),
		}
	}
	rb := d.cfg.resolvedBudget()
	qs.Budget = &wingwire.BudgetState{
		Cores:              d.budgetCores,
		MachineCores:       d.machineCores,
		MemoryBytes:        int64(d.budgetMemory),
		MachineMemoryBytes: int64(d.machineMemory),
		IgnoreExternal:     d.cfg.Budget.IgnoreExternal,
		Source:             string(rb.Source),
		Origin:             rb.Origin,
		Raw:                d.cfg.Budget.Raw,
	}
	qs.IgnoreExternal = d.cfg.Budget.IgnoreExternal
	qs.CapacityChange = d.capacityChange

	remaining := semaphoreRemaining(snap)
	for i, w := range snap.Waiters {
		c := d.byRun[w.RequestID]
		rowID := queueRowIdentity(w.RequestID, c)
		rationale := d.costRationale(c)
		waiter := wingwire.Waiter{
			RunID:           rowID.runID,
			ParticipantID:   rowID.participantID,
			DisplayRunID:    rowID.displayRunID,
			Position:        i + 1,
			Priority:        w.Priority,
			Class:           string(w.Class),
			BackfillCount:   w.BackfillCount,
			BackfillDelayMS: w.BackfillDelayMS,
			Resources: wingwire.HostResources{
				Cores:       float64(w.MilliCores) / 1000.0,
				MemoryBytes: int64(w.MemoryBytes),
			},
			Burst:          w.BurstCores,
			Semaphores:     claimKeys(w.Claims),
			WaitingOn:      waitingOn(w, remaining),
			BlockingReason: d.waiterHostReason(w, snap.Available, rationale),
			CostRationale:  rationale,
		}
		waiter.BlockingReason = queueBlockingReason(waiter.BlockingReason, waiter.WaitingOn, i+1)
		if w.BackfillCount > 0 {
			protection := fmt.Sprintf("protected from further backfill after %d younger grant(s); measured delay spent %dms", w.BackfillCount, w.BackfillDelayMS)
			if waiter.BlockingReason == "" {
				waiter.BlockingReason = protection
			} else {
				waiter.BlockingReason += "; " + protection
			}
		}
		if c != nil {
			waiter.Pipeline = c.pipeline
			waiter.Repo = c.repo
			if !c.startAt.IsZero() {
				waiter.WaitingMS = now.Sub(c.startAt).Milliseconds()
			}
			waiter.CostSource = c.costSource
			waiter.ExpectedDurationMS = c.expectedDurationMS
			waiter.DriftWarning = c.driftWarning
			waiter.Origin = c.origin
		}
		qs.Waiters = append(qs.Waiters, waiter)
	}

	annotateAdmissionWaiting(&qs)
	return qs, snap
}

func leaseHoldsResources(snap admission.Snapshot, ls admission.LeaseState) bool {
	if ls.MilliCores > 0 || ls.MemoryBytes > 0 {
		return true
	}
	for _, sem := range snap.Semaphores {
		for _, hold := range sem.Holds {
			if hold.Lease == ls.ID && !hold.Superseded && hold.Cost > 0 {
				return true
			}
		}
	}
	return false
}

func annotateAdmissionWaiting(qs *wingwire.QueueState) {
	byOwner := make(map[string][]string)
	for _, w := range qs.Waiters {
		if w.ParticipantID != "" {
			byOwner[w.RunID] = append(byOwner[w.RunID], w.ParticipantID)
		}
	}
	for i := range qs.Holders {
		h := &qs.Holders[i]
		if h.ParticipantID != "" || h.Parent != "" || h.Resources.Cores > 0 || h.Resources.MemoryBytes > 0 {
			continue
		}
		active := byOwner[h.RunID]
		if len(active) == 0 {
			continue
		}
		h.AdmissionWaiting = true
		h.ActiveWaiterParticipantIDs = append([]string(nil), active...)
		h.Stalled = false
		h.Recovery = ""
	}
}

func queueBlockingReason(hostReason string, waitingOn []string, position int) string {
	reason := hostReason
	for _, resource := range waitingOn {
		if resource == "cores" || resource == "memory" {
			continue
		}
		semaphoreReason := fmt.Sprintf("waiting for semaphore %q", resource)
		if reason == "" {
			reason = semaphoreReason
		} else {
			reason += "; " + semaphoreReason
		}
	}
	if reason != "" || position <= 1 {
		return reason
	}
	return "waiting behind earlier queued work"
}

func (d *Daemon) attachedChildHoldersLocked(ls admission.LeaseState, now time.Time) []wingwire.Holder {
	var out []wingwire.Holder
	for _, member := range ls.Members {
		if member == ls.RequestID {
			continue
		}
		c := d.byRun[member]
		childID := queueRowIdentity(member, c)
		parentID := queueRowIdentity(ls.RequestID, d.byRun[ls.RequestID])
		child := wingwire.Holder{
			RunID:               childID.runID,
			ParticipantID:       childID.participantID,
			DisplayRunID:        childID.displayRunID,
			Parent:              parentID.runID,
			ParentParticipantID: parentID.participantID,
		}
		if c != nil {
			child.Pipeline = c.pipeline
			child.Repo = c.repo
			child.Origin = c.origin
			if !c.startAt.IsZero() {
				child.ElapsedMS = now.Sub(c.startAt).Milliseconds()
			}
		}
		out = append(out, child)
	}
	return out
}

type queueIdentity struct {
	runID         string
	participantID string
	displayRunID  string
}

func queueRowIdentity(participantID string, c *conn) queueIdentity {
	runID := participantID
	displayRunID := ""
	if c != nil {
		if c.ownerRunID != "" {
			runID = c.ownerRunID
		}
		displayRunID = c.displayRunID
	}
	if runID == participantID {
		if owner, label, ok := decodeNodeParticipantID(participantID); ok {
			runID = owner
			if displayRunID == "" {
				displayRunID = label
			}
		}
	}
	id := queueIdentity{runID: runID, displayRunID: displayRunID}
	if participantID != runID {
		id.participantID = participantID
	}
	return id
}

func decodeNodeParticipantID(participantID string) (ownerRunID, displayRunID string, ok bool) {
	for _, marker := range []string{"/node-host/", "/node-semaphore/"} {
		owner, encoded, found := strings.Cut(participantID, marker)
		if !found || owner == "" || encoded == "" {
			continue
		}
		node, err := base64.RawURLEncoding.DecodeString(encoded)
		if err != nil {
			return "", "", false
		}
		return owner, owner + "/" + string(node), true
	}
	return "", "", false
}

func annotateSemaphoreETA(qs *wingwire.QueueState, snap admission.Snapshot) {
	starts, clear := simulateAdmissionETA(qs, snap)
	for i := range qs.Waiters {
		qs.Waiters[i].ExpectedStartMS = nil
		ms, ok := finiteETA(starts[i])
		if ok {
			qs.Waiters[i].ExpectedStartMS = &ms
		}
	}
	qs.ExpectedClearMS = nil
	if ms, ok := finiteETA(clear); ok {
		qs.ExpectedClearMS = &ms
	}
}

func semaphoreETAHolderRows(qs *wingwire.QueueState, snap admission.Snapshot) map[admission.LeaseID]wingwire.Holder {
	byParticipant := make(map[string]wingwire.Holder, len(qs.Holders))
	for _, h := range qs.Holders {
		id := h.ParticipantID
		if id == "" {
			id = h.RunID
		}
		byParticipant[id] = h
	}
	rows := make(map[admission.LeaseID]wingwire.Holder, len(snap.Leases))
	for _, ls := range snap.Leases {
		if h, ok := byParticipant[ls.RequestID]; ok {
			rows[ls.ID] = h
		}
	}
	return rows
}

func remainingMS(expectedMS, elapsedMS int64) float64 {
	if expectedMS <= 0 {
		return math.Inf(1)
	}
	rem := float64(expectedMS - elapsedMS)
	if rem <= 0 {
		return math.Inf(1)
	}
	return rem
}

func durationMS(expectedMS int64) float64 {
	if expectedMS <= 0 {
		return math.Inf(1)
	}
	return float64(expectedMS)
}

func coresExternalSource(measured, attributed bool) string {
	if measured && !attributed {
		return wingwire.ExternalUnattributed
	}
	return externalSource(measured)
}

func externalSource(measured bool) string {
	if measured {
		return wingwire.ExternalMeasured
	}
	return wingwire.ExternalUnmeasured
}

func waitingOn(w admission.WaiterState, remaining map[string]int) []string {
	var keys []string
	if w.CPUBlocked {
		keys = append(keys, "cores")
	}
	if w.MemoryBlocked {
		keys = append(keys, "memory")
	}
	for _, c := range w.Claims {
		if room, ok := remaining[c.Key]; ok && room < c.Cost {
			keys = append(keys, c.Key)
		}
	}
	return keys
}

func effectiveCapacity(ss admission.SemaphoreState) int {
	eff := 0
	for _, h := range ss.Holds {
		if h.Superseded {
			continue
		}
		if eff == 0 || h.Capacity < eff {
			eff = h.Capacity
		}
	}
	if eff == 0 {
		return ss.LastCapacity
	}
	return eff
}

func (d *Daemon) hostBlockingReasonLocked(c *conn, snap admission.Snapshot) string {
	for _, w := range snap.Waiters {
		if w.RequestID == c.runID {
			return d.waiterHostReason(w, snap.Available, d.costRationale(c))
		}
	}
	return ""
}

func (d *Daemon) waiterHostReason(w admission.WaiterState, room admission.HostResources, rationale string) string {
	if w.CPUBlocked {
		external := ""
		if !d.cfg.Budget.IgnoreExternal && d.cpuMeasured && d.externalCores > 0 {
			external = fmt.Sprintf(" (external load %s)", trimCores(d.externalCores))
		}
		if !d.cfg.Budget.IgnoreExternal && d.unresolvedCores > 0 {
			external = fmt.Sprintf(" (%s cores unresolved pending the next CPU sample)", trimCores(d.unresolvedCores))
		}
		return "needs " + trimCores(float64(w.MilliCores)/1000) + " cores" + costParen(rationale) + "; " + trimCores(float64(room.MilliCores)/1000) + " available" + external
	}
	if w.MemoryBlocked {
		external := ""
		if !d.cfg.Budget.IgnoreExternal && d.memMeasured && d.externalMem > 0 {
			external = fmt.Sprintf(" (external load %s)", humanBytesShort(float64(d.externalMem)))
		}
		return fmt.Sprintf("needs %s%s; %s available%s", humanBytesShort(float64(w.MemoryBytes)), costParen(rationale), humanBytesShort(float64(room.MemoryBytes)), external)
	}
	return ""
}

func costParen(rationale string) string {
	if rationale == "" {
		return ""
	}
	return " (" + rationale + ")"
}

func (d *Daemon) costRationale(c *conn) string {
	if c == nil {
		return ""
	}
	return wingwire.CostRationale(wingwire.CostSource(c.costSource), c.sampleCount)
}

func trimCores(v float64) string {
	var buffer [32]byte
	digits := strconv.AppendFloat(buffer[:0], v, 'f', 3, 64)
	n := len(digits)
	for n > 1 && digits[n-1] == '0' && digits[n-2] != '.' {
		n--
	}
	return string(digits[:n])
}

func humanBytesShort(v float64) string {
	const unit = 1024.0
	if v < unit {
		return fmt.Sprintf("%.0fB", v)
	}
	units := []string{"KiB", "MiB", "GiB", "TiB"}
	n := v
	i := -1
	for n >= unit && i < len(units)-1 {
		n /= unit
		i++
	}
	return fmt.Sprintf("%.1f%s", n, units[i])
}

func claimKeys(claims []admission.ClaimState) []string {
	if len(claims) == 0 {
		return nil
	}
	out := make([]string, 0, len(claims))
	for _, c := range claims {
		out = append(out, c.Key)
	}
	return out
}
