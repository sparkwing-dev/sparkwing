package wingd

import (
	"encoding/base64"
	"fmt"
	"math"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/admission"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func stallRecoveryCommand(runID string) string {
	return fmt.Sprintf("sparkwing runs cancel --run %s", runID)
}

// perf: ETA simulation can outlast a health probe on a deep queue. Only the snapshot
// holds d.mu. Concurrent readers share the returned slices; callers must leave them unchanged.
func (d *Daemon) readQueueState() wingwire.QueueState {
	return d.readQueueStateWithEstimator(annotateQueueETA)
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
	qs := wingwire.QueueState{AdmissionRevision: d.admissionRevision}
	qs.DaemonVersion = d.cfg.Version
	qs.AdmissionMode = string(d.cfg.admissionPolicy().Mode)
	if !d.startedAt.IsZero() {
		qs.DaemonUptimeMS = d.now().Sub(d.startedAt).Milliseconds()
	}

	var usedMilli int64
	var usedMem uint64
	for _, ls := range snap.Leases {
		usedMilli += ls.MilliCores
		usedMem += ls.MemoryBytes
	}
	grantCores := float64(min64(snap.TotalMilliCores, snap.HeadroomMilliCores)-usedMilli) / 1000.0
	if grantCores < 0 {
		grantCores = 0
	}
	grantMem := float64(int64(minU64(snap.TotalMemoryBytes, snap.HeadroomMemoryBytes)) - int64(usedMem))
	if grantMem < 0 {
		grantMem = 0
	}
	capCores := float64(snap.TotalMilliCores) / 1000.0
	heldCores := float64(usedMilli) / 1000.0
	capMem := float64(snap.TotalMemoryBytes)
	heldMem := float64(usedMem)
	qs.Resources = append(qs.Resources,
		wingwire.ResourceState{
			Key:            "cores",
			Capacity:       capCores,
			Held:           heldCores,
			Reserved:       d.reservedCores,
			External:       d.externalCores,
			ExternalSource: coresExternalSource(d.cpuMeasured, d.externalAttributed),
			MinShare:       math.Min(d.minShareCores, capCores),
			Available:      grantCores,
		},
		wingwire.ResourceState{
			Key:            "memory",
			Capacity:       capMem,
			Held:           heldMem,
			Reserved:       float64(d.reservedMem),
			External:       float64(d.externalMem),
			ExternalSource: externalSource(d.memMeasured),
			Available:      grantMem,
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

	now := d.now()
	usages := d.holderProcessUsagesLocked()
	for _, ls := range snap.Leases {
		rowID := queueRowIdentity(ls.RequestID, d.byRun[ls.RequestID])
		charge, recorded := d.leaseCharge[ls.ID]
		if !recorded {
			charge = wingwire.HostResources{Cores: float64(ls.MilliCores) / 1000.0, MemoryBytes: int64(ls.MemoryBytes)}
		}
		h := wingwire.Holder{
			RunID:         rowID.runID,
			ParticipantID: rowID.participantID,
			DisplayRunID:  rowID.displayRunID,
			Resources:     charge,
			Burst:         ls.BurstCores,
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
			if c.stalled {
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

	remaining := map[string]float64{}
	for _, r := range qs.Resources {
		remaining[r.Key] = r.Available
	}
	available := map[string]wingwire.ResourceState{}
	for _, r := range qs.Resources {
		if r.Key == "cores" {
			r.External, r.MinShare = d.cpuPressureLocked(snap)
		} else if qs.IgnoreExternal {
			r.External = 0
		}
		available[r.Key] = r
	}
	if usedMilli == 0 {
		remaining["cores"] = capCores
		cores := available["cores"]
		cores.Available = capCores
		available["cores"] = cores
	}
	for i, w := range snap.Waiters {
		c := d.byRun[w.RequestID]
		rowID := queueRowIdentity(w.RequestID, c)
		rationale := d.costRationale(c)
		blocking := w
		if w.SoftCores && admission.SoftCoresFit(w.MilliCores, usedMilli, snap.TotalMilliCores, snap.HeadroomMilliCores) {
			blocking.MilliCores = 0
		}
		waiter := wingwire.Waiter{
			RunID:           rowID.runID,
			ParticipantID:   rowID.participantID,
			DisplayRunID:    rowID.displayRunID,
			Position:        i + 1,
			Priority:        w.Priority,
			Class:           string(w.Class),
			Rank:            w.Rank,
			RankYielded:     w.RankYielded,
			BackfillCount:   w.BackfillCount,
			BackfillDelayMS: w.BackfillDelayMS,
			Resources: wingwire.HostResources{
				Cores:       float64(w.MilliCores) / 1000.0,
				MemoryBytes: int64(w.MemoryBytes),
			},
			Burst:          w.BurstCores,
			WaitingOn:      waitingOn(blocking, remaining),
			BlockingReason: hostBlockingReason(float64(blocking.MilliCores)/1000.0, float64(w.MemoryBytes), available, rationale),
			CostRationale:  rationale,
		}
		waiter.BlockingReason = queueBlockingReason(waiter.BlockingReason, i+1)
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

	return qs, snap
}

func queueBlockingReason(reason string, position int) string {
	if reason != "" || position <= 1 {
		return reason
	}
	return "waiting behind earlier queued work"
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
	owner, encoded, found := strings.Cut(participantID, "/node-host/")
	if !found || owner == "" || encoded == "" {
		return "", "", false
	}
	node, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return "", "", false
	}
	return owner, owner + "/" + string(node), true
}

func annotateQueueETA(qs *wingwire.QueueState, snap admission.Snapshot) {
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

func etaHolderRows(qs *wingwire.QueueState, snap admission.Snapshot) map[admission.LeaseID]wingwire.Holder {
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

func min64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

func minU64(a, b uint64) uint64 {
	if a < b {
		return a
	}
	return b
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

func waitingOn(w admission.WaiterState, remaining map[string]float64) []string {
	var keys []string
	if cores := float64(w.MilliCores) / 1000.0; cores > 0 && remaining["cores"] < cores {
		keys = append(keys, "cores")
	}
	if mem := float64(w.MemoryBytes); mem > 0 && remaining["memory"] < mem {
		keys = append(keys, "memory")
	}
	return keys
}

func (d *Daemon) hostBlockingReasonLocked(c *conn, snap admission.Snapshot) string {
	res := c.resources
	if res.Cores <= 0 && res.MemoryBytes <= 0 {
		return ""
	}
	var usedMilli int64
	var usedMem uint64
	for _, ls := range snap.Leases {
		usedMilli += ls.MilliCores
		usedMem += ls.MemoryBytes
	}
	grantCores := float64(min64(snap.TotalMilliCores, snap.HeadroomMilliCores)-usedMilli) / 1000.0
	if grantCores < 0 {
		grantCores = 0
	}
	if usedMilli == 0 {
		grantCores = float64(snap.TotalMilliCores) / 1000.0
	}
	grantMem := float64(int64(minU64(snap.TotalMemoryBytes, snap.HeadroomMemoryBytes)) - int64(usedMem))
	if grantMem < 0 {
		grantMem = 0
	}
	extCores, minShare := d.cpuPressureLocked(snap)
	extMem := float64(d.externalMem)
	if d.cfg.Budget.IgnoreExternal {
		extMem = 0
	}
	avail := map[string]wingwire.ResourceState{
		"cores":  {Key: "cores", Available: grantCores, External: extCores, MinShare: minShare, ExternalSource: coresExternalSource(d.cpuMeasured, d.externalAttributed)},
		"memory": {Key: "memory", Available: grantMem, External: extMem, ExternalSource: externalSource(d.memMeasured)},
	}
	if softCoreCostSource(wingwire.CostSource(c.costSource)) &&
		admission.SoftCoresFit(int64(math.Round(res.Cores*1000)), usedMilli, snap.TotalMilliCores, snap.HeadroomMilliCores) {
		res.Cores = 0
	}
	return hostBlockingReason(res.Cores, float64(res.MemoryBytes), avail, d.costRationale(c))
}

func hostBlockingReason(needCores, needMem float64, available map[string]wingwire.ResourceState, rationale string) string {
	if needCores > 0 {
		if r, ok := available["cores"]; ok && r.Available < needCores {
			ext := ""
			if r.External > 0 && r.ExternalSource != wingwire.ExternalUnmeasured {
				ext = fmt.Sprintf(" (external load %s)", trimCores(r.External))
				if r.MinShare > 0 {
					ext = fmt.Sprintf(" (external load %s, minimum CPU share %s)", trimCores(r.External), trimCores(r.MinShare))
				}
			}
			return fmt.Sprintf("needs %s cores%s; %s available%s", trimCores(needCores), costParen(rationale), trimCores(r.Available), ext)
		}
	}
	if needMem > 0 {
		if r, ok := available["memory"]; ok && r.Available < needMem {
			ext := ""
			if r.External > 0 && r.ExternalSource != wingwire.ExternalUnmeasured {
				ext = fmt.Sprintf(" (external load %s)", humanBytesShort(r.External))
			}
			return fmt.Sprintf("needs %s%s; %s available%s", humanBytesShort(needMem), costParen(rationale), humanBytesShort(r.Available), ext)
		}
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

func trimCores(v float64) string { return fmt.Sprintf("%.1f", v) }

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

// safety: a wait reason blames external CPU only when it lowers the offer below what the reserve and budget allow,
// and names the minimum share only when the share decided the offer.
func (d *Daemon) cpuPressureLocked(snap admission.Snapshot) (external, minShare float64) {
	if !d.externalLimitsCPU || snap.HeadroomMilliCores >= snap.TotalMilliCores {
		return 0, 0
	}
	if d.appliedCores == d.minShareCores {
		minShare = d.minShareCores
	}
	return d.externalCores, minShare
}
