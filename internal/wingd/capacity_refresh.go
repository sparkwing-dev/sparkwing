package wingd

import (
	"math"

	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

const capacityBandFraction = 0.05

type capacityReading struct {
	hostCores       float64
	hostMemory      uint64
	machineCores    float64
	machineMemory   uint64
	containerCores  float64
	containerMemory uint64
	budgetCores     float64
	budgetMemory    uint64
}

func (d *Daemon) deriveCapacity(stat HostStat) capacityReading {
	r := capacityReading{
		hostCores:     max(stat.TotalCores, stat.hostCPUs),
		hostMemory:    stat.TotalMemoryBytes,
		machineCores:  stat.TotalCores,
		machineMemory: stat.TotalMemoryBytes,
	}
	if ccores, cmem := d.container.capacityLimits(); ccores > 0 || cmem > 0 {
		if ccores > 0 && ccores < r.machineCores {
			r.containerCores = ccores
			r.machineCores = ccores
		}
		if cmem > 0 && cmem < r.machineMemory {
			r.containerMemory = cmem
			r.machineMemory = cmem
		}
	}
	r.budgetCores = d.cfg.Budget.CapCores(r.machineCores)
	r.budgetMemory = d.cfg.Budget.CapMemory(r.machineMemory)
	return r
}

func (d *Daemon) applyCapacity(stat HostStat) {
	cap := d.deriveCapacity(stat)

	d.mu.Lock()
	if err := d.reapAdmissionLocked(); err != nil {
		d.mu.Unlock()
		d.cfg.logf("reconcile admission process: %v", err)
		return
	}
	d.hostCores, d.hostMemory = cap.hostCores, cap.hostMemory
	d.machineCores, d.machineMemory = cap.machineCores, cap.machineMemory
	d.containerCores, d.containerMemory = cap.containerCores, cap.containerMemory
	memBand := uint64(capacityBandFraction * float64(d.budgetMemory))
	coresMoved := cap.budgetCores != d.budgetCores
	memMoved := absDiffU(cap.budgetMemory, d.budgetMemory) >= memBand
	if !coresMoved && !memMoved {
		d.mu.Unlock()
		return
	}

	usedCores, usedMem := d.usedLocked()
	applyCores := math.Max(cap.budgetCores, usedCores)
	applyMem := cap.budgetMemory
	if applyMem < usedMem {
		applyMem = usedMem
	}
	if applyCores == d.budgetCores && applyMem == d.budgetMemory {
		d.mu.Unlock()
		return
	}
	if err := d.ledger.ResizeTotals(applyCores, applyMem); err != nil {
		d.mu.Unlock()
		d.cfg.logf("capacity resize: %v", err)
		return
	}
	if err := d.commitAdmissionLocked(); err != nil {
		d.mu.Unlock()
		d.cfg.logf("persist capacity: %v", err)
		return
	}
	oldCores := d.budgetCores
	d.budgetCores, d.budgetMemory = applyCores, applyMem
	d.capacityChange = &wingwire.CapacityChange{
		FromCores: oldCores,
		ToCores:   applyCores,
		AtMS:      d.now().UnixMilli(),
	}
	d.mu.Unlock()

	d.cfg.logf("capacity changed: %.1f -> %.1f cores", oldCores, applyCores)
}
