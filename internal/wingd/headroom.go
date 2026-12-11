package wingd

import (
	"context"
	"errors"
	"fmt"
	"math"
	"runtime"
	"sort"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
)

const loadEMAAlpha = 0.4

const unattributedResidual = 0.05

func (d *Daemon) sampleLoop(ctx context.Context) {
	t := time.NewTicker(d.cfg.sampleInterval())
	defer t.Stop()
	capEvery := d.cfg.capacityInterval()
	lastCap := d.now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.quit:
			return
		case <-t.C:
			now := d.now()
			refreshCapacity := now.Sub(lastCap) >= capEvery
			d.refreshHostSample(refreshCapacity)
			if refreshCapacity {
				lastCap = now
			}
		}
	}
}

func (d *Daemon) refreshHeadroom() {
	d.refreshHostSample(false)
}

func (d *Daemon) refreshHostSample(refreshCapacity bool) {
	d.pollHost(refreshCapacity, 0)
}

func (d *Daemon) pollHost(refreshCapacity bool, maxAge time.Duration) {
	d.sampleMu.Lock()
	defer d.sampleMu.Unlock()
	if maxAge > 0 && time.Since(d.lastPoll) < maxAge {
		return
	}
	roots := d.holderSample()
	stat, ownedByRoot, ownedMeasured, err := d.sampleHostAndOwned(roots)
	d.lastPoll = time.Now()
	if err != nil {
		at := d.now()
		d.recordJobCPU(roots, nil, at)
		d.sampleProcessUsage(roots, &processCPUObservation{at: at})
		d.cfg.logf("host sample: %v", err)
		d.applyHeadroomForRoots(HostStat{sampleFailed: true}, roots, nil, false)
		return
	}
	at := stat.CPUWindowEnd
	if at.IsZero() {
		at = d.now()
	}
	if !ownedMeasured {
		ownedByRoot = nil
	}
	age := d.now().Sub(at)
	obs := &processCPUObservation{at: at, unchanged: stat.cpuWindowUnchanged && age >= 0 && age <= d.stallSampleMaxAge()}
	if !obs.unchanged {
		obs.byRoot = d.recordJobCPU(roots, ownedByRoot, at)
	}
	d.sampleProcessUsage(roots, obs)
	if refreshCapacity {
		d.applyCapacity(stat)
	}
	stat = d.container.apply(stat)
	d.applyHeadroomForRoots(stat, roots, ownedByRoot, ownedMeasured)
}

func (d *Daemon) sampleHostAndOwned(roots []OwnedRoot) (HostStat, map[int]float64, bool, error) {
	if paired, ok := d.sampler.(pairedHostOwnedSampler); ok {
		return paired.SampleWithOwned(roots, d.container.arbitratedCores(float64(runtime.NumCPU())))
	}
	stat, err := d.sampler.Sample()
	if err != nil {
		if owned, ok := d.ownedSampler.(*ownedProcSampler); ok {
			owned.forgetSamples(time.Time{})
		}
		return stat, nil, false, err
	}
	// safety: a reading with nothing held still reaches the sampler, because that
	// is the reading where it drops what it measured and moves its clock. Returning
	// here instead freezes both, and holding a run again then charges it every
	// interval nobody held it.
	if sampler, ok := d.ownedSampler.(interface {
		sampleWithDeferred([]OwnedRoot, float64) (map[int]float64, float64, bool)
	}); ok {
		// safety: Linux grants CPU quota over a period. A process can run faster during
		// a shorter interval and can have a wider affinity than the controller.
		byRoot, deferred, measured := sampler.sampleWithDeferred(roots, max(stat.hostCPUs, stat.TotalCores))
		stat.deferredOwnedCores = deferred
		return stat, byRoot, measured, nil
	}
	byRoot, measured := d.ownedSampler.CPUUsage(roots, d.container.arbitratedCores(stat.TotalCores))
	return stat, byRoot, measured, nil
}

func (d *Daemon) applyHeadroomForRoots(stat HostStat, roots []OwnedRoot, ownedByRoot map[int]float64, ownedMeasured bool) {
	d.mu.Lock()
	if err := d.reapAdmissionLocked(); err != nil {
		d.mu.Unlock()
		d.cfg.logf("reconcile admission process: %v", err)
		return
	}
	now := d.now()
	if stat.sampleFailed {
		stat.TotalCores, stat.TotalMemoryBytes = d.machineCores, d.machineMemory
	}
	ownedBusy, withoutProcess, awaitingMeasure, processGone := d.ownedBusyLocked(roots, ownedByRoot)

	if !ownershipOf(roots).revoked() {
		ownedBusy += stat.deferredOwnedCores
	}
	impossible := false
	if stat.CPUMeasured && ownedBusy > stat.BusyCores {
		// safety: this daemon's runs cannot have used more CPU than the host ran. A
		// larger figure is impossible, and trimming it to fit would leave external at
		// zero -- which is the over-admission it was meant to stop -- so the reading
		// is treated as one that measured nothing and charges the host in full.
		ownedBusy, ownedMeasured, impossible = 0, false, true
	}
	if stat.CPUMeasured {
		d.attribution.samples++
		// safety: one reading is counted under one cause, worst first, so the
		// counts stay disjoint. A sampler that read nothing explains every run's
		// missing figure, so the per-run causes say nothing more.
		switch {
		case !ownedMeasured, impossible:
			d.attribution.samplerUnreadable++
		case withoutProcess:
			d.attribution.runsWithoutProcess++
		case processGone:
			d.attribution.runsProcessGone++
		case awaitingMeasure:
			d.attribution.runsAwaitingMeasure++
		}
		attributed := ownedMeasured && !impossible && !withoutProcess && !awaitingMeasure && !processGone
		if attributed {
			d.attribution.attributed++
		}
		unattributed := 0.0
		if !attributed {
			unattributed = 1
		}
		if !d.unattributedInit {
			d.smoothedUnattributed, d.unattributedInit = unattributed, true
		} else {
			d.smoothedUnattributed = loadEMAAlpha*unattributed + (1-loadEMAAlpha)*d.smoothedUnattributed
		}
	}
	if stat.CPUMeasured || stat.LoadMeasured || stat.MemoryMeasured {
		d.measuredAt = now
	}

	hostExternal := coresExternal(stat, stat.BusyCores, ownedBusy, ownedMeasured)
	rawExternal, knownExternal := hostExternal, hostExternal
	switch {
	case !ownedMeasured || withoutProcess || awaitingMeasure || processGone:
		knownExternal = 0
	case stat.HasExternalBreakdown:
		knownExternal = min(hostExternal, stat.KnownExternalCores)
	}
	if stat.scopedCPU != nil {
		knownExternal, rawExternal = stat.scopedCPU.externalBounds(stat.TotalCores, stat.BusyCores, knownExternal, hostExternal)
	}
	scopeChanged := stat.TotalCores != d.appliedMachineCores || stat.cpuAffinity != d.appliedAffinity
	if !d.loadInit || scopeChanged {
		d.smoothedLoad = stat.LoadAverage
		d.loadInit = true
	} else {
		d.smoothedLoad = loadEMAAlpha*stat.LoadAverage + (1-loadEMAAlpha)*d.smoothedLoad
	}
	if !stat.CPUMeasured {
		d.smoothedExternal = 0
		d.externalInit = false
		d.smoothedUnattributed = 0
		d.unattributedInit = false
	} else if !d.externalInit || scopeChanged {
		d.smoothedExternal = rawExternal
		d.externalInit = true
	} else {
		d.smoothedExternal = loadEMAAlpha*rawExternal + (1-loadEMAAlpha)*d.smoothedExternal
	}
	load, externalCores := d.smoothedLoad, d.smoothedExternal
	unresolved := max(0, rawExternal-knownExternal)
	if !stat.CPUMeasured {
		unresolved = stat.TotalCores * (1 - d.cfg.headroomFraction())
		externalCores = unresolved
	}
	if unresolved > 0 {
		externalCores = max(externalCores, rawExternal)
	}

	usedCores, usedMem := d.usedLocked()
	frac := d.cfg.headroomFraction()

	reservedCores := frac * stat.TotalCores
	reservedMem, externalMem := memReserveAndExternal(stat, usedMem, frac)

	if stat.sampleFailed && d.headroomInit {
		reservedMem, externalMem = d.reservedMem, d.externalMem
	}

	admitExternalCores, admitExternalMem := externalCores, externalMem
	if d.cfg.Budget.IgnoreExternal {
		admitExternalCores, admitExternalMem = 0, 0
	}
	targetCores := stat.TotalCores - reservedCores - admitExternalCores
	if targetCores < 0 {
		targetCores = 0
	}
	targetMem := headroomFromReserveExternal(stat.TotalMemoryBytes, reservedMem, admitExternalMem)
	if stat.sampleFailed && d.headroomInit {
		targetMem = d.appliedMem
	}

	grantable := stat.TotalCores - reservedCores

	saturated := grantable > 0 && coresContention(stat, load, usedCores) >= contentionSaturationFraction*grantable
	d.updateContentionLocked(saturated, d.cfg.sampleInterval().Milliseconds(), now)

	coresBand := math.Max(0.5, 0.05*stat.TotalCores)
	memBand := uint64(0.05 * float64(stat.TotalMemoryBytes))
	changed := !d.headroomInit || scopeChanged ||
		math.Abs(targetCores-d.appliedCores) >= coresBand ||
		absDiffU(targetMem, d.appliedMem) >= memBand ||
		(unresolved > 0 && targetCores < d.appliedCores) ||
		(unresolved > 0) != (d.unresolvedCores > 0) ||
		d.cpuMeasured != stat.CPUMeasured ||
		d.memMeasured != stat.MemoryMeasured ||
		now.Sub(d.headroomAt) >= d.cfg.headroomMaxAge()
	sample := map[string]any{
		"total_cores": stat.TotalCores, "total_memory": stat.TotalMemoryBytes,
		"reserved_cores": reservedCores, "reserved_memory": reservedMem,
		"cpu_measured": stat.CPUMeasured, "host_busy_cores": stat.BusyCores, "owned_cores": ownedBusy,
		"raw_external_cores": rawExternal, "known_external_cores": max(0, rawExternal-unresolved), "unresolved_cores": unresolved,
		"external_cores": externalCores, "external_memory": externalMem,
		"budget": journalBudget(d.cfg.Budget), "target_cores": targetCores, "target_memory": targetMem, "changed": changed,
	}
	if stat.CPUMeasured && !stat.CPUWindowStart.IsZero() && stat.CPUWindowEnd.After(stat.CPUWindowStart) {
		sample["sample_start"], sample["sample_end"] = stat.CPUWindowStart.UTC(), stat.CPUWindowEnd.UTC()
	}
	if stat.scopedCPU != nil {
		sample["host_capacity_cores"], sample["host_external_upper_cores"] = stat.scopedCPU.host, hostExternal
	}
	d.recordJournal("headroom_sample", nil, sample)
	if !changed {
		d.mu.Unlock()
		return
	}
	// safety: queue reports must use the observations that determined the applied headroom.
	d.reservedCores = reservedCores
	d.externalCores = externalCores
	d.unresolvedCores = unresolved
	d.externalAttributed = unresolved == 0 && d.smoothedUnattributed < unattributedResidual
	d.reservedMem = reservedMem
	d.externalMem = externalMem
	d.cpuMeasured = stat.CPUMeasured
	d.memMeasured = stat.MemoryMeasured
	d.headroomAt = now
	d.appliedMachineCores, d.appliedAffinity = stat.TotalCores, stat.cpuAffinity
	d.appliedCores = targetCores
	d.appliedMem = targetMem
	d.headroomInit = true

	events, err := d.ledger.SetHeadroom(targetCores, targetMem)
	if err != nil {
		d.mu.Unlock()
		d.cfg.logf("set headroom: %v", err)
		return
	}
	d.routeLocked(events)
	if len(events) == 0 {
		d.captureAdmissionDeliveriesLocked(d.waiterDeliveriesLocked())
	}
	if err := d.commitAdmissionLocked(); err != nil {
		d.mu.Unlock()
		d.cfg.logf("persist headroom: %v", err)
		return
	}
	d.mu.Unlock()
	d.cfg.logf("headroom: %.1f cores grantable (reserve %.1f, external %s)", targetCores, reservedCores,
		externalWord(stat.CPUMeasured, fmt.Sprintf("%.1f", externalCores)))
	if !stat.MemoryMeasured {
		d.cfg.logf("headroom: memory external unmeasured (host sensor unavailable); none subtracted")
	}
}

func headroomFromReserveExternal(total, reserved, external uint64) uint64 {
	avail := int64(total) - int64(reserved) - int64(external)
	if avail < 0 {
		return 0
	}
	return uint64(avail)
}

func memReserveAndExternal(stat HostStat, usedMem uint64, frac float64) (reserved, external uint64) {
	reserved = uint64(frac * float64(stat.TotalMemoryBytes))
	if !stat.MemoryMeasured {
		return reserved, 0
	}
	if stat.TotalMemoryBytes >= stat.FreeMemoryBytes {
		consumed := stat.TotalMemoryBytes - stat.FreeMemoryBytes
		if consumed > usedMem {
			external = consumed - usedMem
		}
	}
	return reserved, external
}

func coresExternal(stat HostStat, busy, ownedBusy float64, ownedMeasured bool) float64 {
	if !stat.CPUMeasured {
		return 0
	}
	if !ownedMeasured {
		return busy
	}
	external := busy - ownedBusy
	if external < 0 {
		return 0
	}
	return external
}

type externalAttribution struct {
	samples             int64
	samplerUnreadable   int64
	runsWithoutProcess  int64
	runsAwaitingMeasure int64
	runsProcessGone     int64
	attributed          int64
}

func (d *Daemon) ownedBusyLocked(roots []OwnedRoot, ownedByRoot map[int]float64) (owned float64, withoutProcess, awaitingMeasure, processGone bool) {
	sample := ownershipOf(roots)
	if sample.revoked() {
		return sample.receiptCores, false, true, false
	}
	if sample.stale() {
		// safety: adding a claim preserves CPU measured under the captured roots.
		// The changed membership can invalidate its distribution among jobs.
		for _, root := range roots {
			owned += ownedByRoot[root.PID]
		}
		return owned, false, true, false
	}
	counted := map[int]struct{}{}
	for _, c := range d.byRun {
		if c.role == roleHolder && c.pid <= 0 {
			withoutProcess = true
		}
	}
	for _, root := range roots {
		counted[root.PID] = struct{}{}
		cores, measured := ownedByRoot[root.PID]
		if !measured {
			// safety: a run this daemon has already measured, whose process is now
			// gone while it still holds, is a run that died without releasing. That
			// is a fault, where a run waiting for its second reading is not, and the
			// two are only separable by remembering which pids had a figure.
			if _, seen := d.measuredPIDs[root.PID]; seen {
				processGone = true
			} else {
				awaitingMeasure = true
			}
			continue
		}
		d.measuredPIDs[root.PID] = struct{}{}
		owned += cores
	}
	for pid := range d.measuredPIDs {
		if _, held := counted[pid]; !held {
			delete(d.measuredPIDs, pid)
		}
	}
	return owned, withoutProcess, awaitingMeasure, processGone
}

func (d *Daemon) closeFamilyCustodyLocked() {
	if d.familyCustody != nil {
		d.familyCustody.closed.Store(true)
	}
	d.familyHolder, d.familyCustody = nil, nil
}

// safety: a collector running across a lease transition must lose its earlier proof of sole ownership.
func (d *Daemon) resetFamilyCustodyLocked(change membershipChange, primaryPIDs ...int) {
	d.changeMembershipLocked(change, primaryPIDs...)
	d.closeFamilyCustodyLocked()
	var sole *conn
	for _, c := range d.byRun {
		if c.role != roleHolder {
			continue
		}
		if sole != nil || c.pid <= 0 {
			return
		}
		sole = c
	}
	if sole != nil {
		d.familyHolder, d.familyCustody = sole, &familyCustody{since: d.now()}
	}
}

func (d *Daemon) holderSample() []OwnedRoot {
	d.mu.Lock()
	defer d.mu.Unlock()
	byPID := map[int]*OwnedRoot{}
	add := func(pid int, since time.Time) *OwnedRoot {
		root := byPID[pid]
		if root == nil {
			root = &OwnedRoot{PID: pid, HeldSince: since, Births: map[int]string{}}
			byPID[pid] = root
		} else if since.Before(root.HeldSince) {
			root.HeldSince = since
		}
		return root
	}
	jobs := d.measurementPIDsLocked()
	for _, c := range d.byRun {
		if c.role != roleHolder || c.pid <= 0 {
			continue
		}
		root := add(c.pid, c.startAt)
		if root.leaseRootSince.IsZero() || c.startAt.Before(root.leaseRootSince) {
			root.leaseRootSince = c.startAt
		}
		if c == d.familyHolder {
			root.custody = d.familyCustody
		}
		if ticket := d.admissionTickets[c.ticketID]; ticket != nil {
			root.Births[c.pid] = ticket.Input.ProcessBirth
		}
		if pid := c.samplePID(); pid > 0 && pid != c.pid {
			root = add(pid, c.startAt)
			if c == d.familyHolder {
				root.custody = d.familyCustody
			}
			root.Births[pid] = c.measurementBirth
		}
		var scope *jobCPUScope
		if pid := jobs[c]; pid != 0 && pid == root.PID {
			if c.measurementPID == pid {
				root.Births[pid] = c.measurementBirth
			}
			scope = &jobCPUScope{holder: c, version: c.measurementVersion, partial: root.Births[pid] == ""}
			root.scope = scope
		}
		if ticket := d.admissionTickets[c.ticketID]; ticket != nil {
			for pid, cmd := range ticket.Commands {
				actual, err := procgroup.ProcessBirth(pid)
				if errors.Is(err, procgroup.ErrProcessAbsent) || err == nil && actual != cmd.Birth {
					if scope != nil && !cmd.Finished {
						scope.partial = true
					}
					delete(ticket.Commands, pid)
					if !cmd.Finished {
						d.changeMembershipLocked(coverageRevoked)
					}
					continue
				}
				if err != nil {
					if scope != nil {
						scope.partial = true
					}
					continue
				}
				if root.registered == nil {
					root.registered = make(map[int]*commandCounters)
				}
				root.registered[pid] = cmd.Counters
				if cmd.Counters != nil && cmd.Counters.FamilyUncertain && cmd.Counters.At.After(root.uncertainFamilySince) {
					root.uncertainFamilySince = cmd.Counters.At
				}
				root.Members = append(root.Members, pid)
				root.Births[pid] = cmd.Birth
			}
		}
	}
	for _, exit := range d.commandExits {
		root := byPID[exit.Owner]
		if root == nil {
			root = add(exit.Owner, exit.HeldSince)
			root.retired = true
		}
		root.finished = append(root.finished, exit)
	}
	d.commandExits = nil
	if d.membership == nil {
		d.changeMembershipLocked(coverageRevoked)
	}
	sample := &ownershipSample{membership: d.membership}
	roots := make([]OwnedRoot, 0, len(byPID))
	for _, root := range byPID {
		root.ownership = sample
		root.familyObservedSince = d.familyObservedSince
		sort.Ints(root.Members)
		roots = append(roots, *root)
	}
	sort.Slice(roots, func(i, j int) bool { return roots[i].PID < roots[j].PID })
	return roots
}

func coresContention(stat HostStat, load, usedCores float64) float64 {
	if !stat.LoadMeasured {
		return 0
	}
	contention := load - usedCores
	if contention < 0 {
		return 0
	}
	return contention
}

func externalWord(measured bool, value string) string {
	if !measured {
		return "unmeasured"
	}
	return value
}

func (d *Daemon) usedLocked() (cores float64, mem uint64) {
	return d.ledger.Used()
}

func absDiffU(a, b uint64) uint64 {
	if a > b {
		return a - b
	}
	return b - a
}
