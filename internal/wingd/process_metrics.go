package wingd

import (
	"math"
	"slices"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

type usageMetric struct {
	current, peak, integral, seconds float64
	measured                         bool
	at                               time.Time
}

func (m *usageMetric) observe(value float64, measured bool, now time.Time) {
	if !measured {
		m.measured = false
		m.at = now
		return
	}
	if elapsed := now.Sub(m.at).Seconds(); m.measured && elapsed > 0 {
		m.integral += value * elapsed
		m.seconds += elapsed
	}
	m.current, m.measured, m.at = value, true, now
	if value > m.peak {
		m.peak = value
	}
}

func (m *usageMetric) average() float64 {
	if m.seconds == 0 {
		return m.current
	}
	return m.integral / m.seconds
}

type processCPUObservation struct {
	unchanged bool
	at        time.Time
	byRoot    map[int]float64
}

type processMetrics struct {
	heldSince   time.Time
	birth       uint64
	cpu, memory usageMetric
}

func (p *procSampler) recordMetricsLocked(pid int, birth uint64, cpu float64, cpuMeasured bool, memory uint64, memoryMeasured bool, now time.Time, observation *processCPUObservation) {
	if p.metrics == nil {
		p.metrics = map[int]*processMetrics{}
	}
	m := p.metrics[pid]
	if m == nil || m.birth != birth {
		heldSince := time.Time{}
		if m != nil {
			heldSince = m.heldSince
		}
		m = &processMetrics{birth: birth, heldSince: heldSince}
		p.metrics[pid] = m
	}
	if observation == nil {
		m.cpu.observe(cpu, cpuMeasured, now)
	}
	m.memory.observe(float64(memory), memoryMeasured, now)
}

func (p *procSampler) ProcessUsage(pid int) *wingwire.ProcessUsage {
	return p.usageSince(pid, time.Time{})
}

func (p *procSampler) usageSince(pid int, since time.Time) *wingwire.ProcessUsage {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.measurement != nil {
		return p.measurement.usageSince(pid, since)
	}
	m := p.metrics[pid]
	if m == nil || !since.IsZero() && !m.heldSince.Equal(since) {
		return nil
	}
	return &wingwire.ProcessUsage{
		CPUMeasured: m.cpu.measured, MemoryMeasured: m.memory.measured,
		CurrentCPUCores: m.cpu.current, PeakCPUCores: m.cpu.peak, AverageCPUCores: m.cpu.average(),
		CurrentMemoryBytes: uint64(m.memory.current), PeakMemoryBytes: uint64(m.memory.peak), AverageMemoryBytes: uint64(m.memory.average()),
	}
}

func (p *procSampler) retainMetrics(roots []OwnedRoot) {
	p.mu.Lock()
	defer p.mu.Unlock()
	live := make(map[int]bool, len(roots))
	var forgotten map[int]bool
	if p.metrics == nil {
		p.metrics = map[int]*processMetrics{}
	}
	forget := func(root int) {
		if forgotten == nil {
			forgotten = make(map[int]bool)
		}
		forgotten[root] = true
		delete(p.last, root)
		for pid := range p.tree[root] {
			delete(p.last, pid)
		}
		delete(p.tree, root)
	}
	for _, root := range roots {
		live[root.PID] = true
		if prior := p.metrics[root.PID]; prior == nil || !prior.heldSince.Equal(root.HeldSince) {
			forget(root.PID)
			p.metrics[root.PID] = &processMetrics{heldSince: root.HeldSince}
		}
	}
	for pid := range p.metrics {
		if !live[pid] {
			forget(pid)
			delete(p.metrics, pid)
		}
	}
	if len(forgotten) != 0 {
		p.families.mu.Lock()
		defer p.families.mu.Unlock()
		for id, sample := range p.families.last {
			if forgotten[sample.owner] {
				delete(p.families.last, id)
			}
		}
		for pid, row := range p.families.lastFamily {
			if forgotten[row.owner] {
				row.owner = -1
				p.families.lastFamily[pid] = row
			}
		}
	}
}

func (d *Daemon) processUsage(pid int) *wingwire.ProcessUsage {
	if sampler, ok := d.procSampler.(interface {
		ProcessUsage(int) *wingwire.ProcessUsage
	}); ok {
		return sampler.ProcessUsage(pid)
	}
	return nil
}

func (d *Daemon) measurementPIDsLocked() map[*conn]int {
	byHolder := map[int]int{}
	bySample := map[int]int{}
	pids := make(map[*conn]int, len(d.byRun))
	for _, c := range d.byRun {
		if c.role != roleHolder {
			continue
		}
		pid := c.samplePID()
		pids[c] = pid
		bySample[pid]++
		byHolder[c.pid]++
	}
	for c, pid := range pids {
		if pid <= 0 || bySample[pid] > 1 || byHolder[pid] > 1 || byHolder[pid] == 1 && c.pid != pid {
			delete(pids, c)
		}
	}
	return pids
}

func (d *Daemon) holderProcessUsagesLocked() map[*conn]*wingwire.ProcessUsage {
	usages := make(map[*conn]*wingwire.ProcessUsage, len(d.byRun))
	for c, pid := range d.measurementPIDsLocked() {
		if sampler, ok := d.procSampler.(*procSampler); ok {
			usage := sampler.usageSince(pid, c.startAt)
			if usage != nil && (c.observedMembership != d.membership || c.observedVersion != c.measurementVersion) {
				usage.CPUMeasured = false
			}
			usages[c] = usage
		} else {
			usages[c] = d.processUsage(pid)
		}
	}
	return usages
}

func (d *Daemon) sampleProcessUsage(roots []OwnedRoot, observation *processCPUObservation) {
	roots = slices.DeleteFunc(slices.Clone(roots), func(root OwnedRoot) bool { return root.retired })
	pids := make([]int, 0, len(roots))
	members := map[int][]int{}
	for _, root := range roots {
		pids = append(pids, root.PID)
		if len(root.Members) > 0 {
			members[root.PID] = root.Members
		}
	}
	if sampler, ok := d.procSampler.(*procSampler); ok {
		sampler.mu.Lock()
		if sampler.measurement == nil {
			sampler.measurement = newProcSampler()
		}
		measurement := sampler.measurement
		sampler.mu.Unlock()
		measurement.retainMetrics(roots)
		measurement.sampleMany(pids, members, observation)
		if observation != nil && !observation.unchanged {
			measurement.mu.Lock()
			for _, root := range roots {
				m := measurement.metrics[root.PID]
				if m == nil {
					continue
				}
				value, ok := observation.byRoot[root.PID]
				for _, exit := range root.finished {
					if !exit.HeldSince.Equal(root.HeldSince) {
						ok = false
						break
					}
				}
				m.cpu.observe(value, ok, observation.at)
			}
			measurement.mu.Unlock()
		}
		return
	}
	if sampler, ok := d.procSampler.(procBatchSampler); ok {
		sampler.CPUUsages(pids)
	}
}

func (p *procSampler) unmeasuredMetrics(pids []int, observation *processCPUObservation) {
	p.families.forgetSamples(time.Time{})
	p.mu.Lock()
	defer p.mu.Unlock()
	clear(p.last)
	now := time.Now()
	for _, pid := range pids {
		if m := p.metrics[pid]; m != nil {
			if observation == nil {
				m.cpu.observe(0, false, now)
			}
			m.memory.observe(0, false, now)
		}
	}
}

// safety: a PID-only custom sampler cannot separate overlapping trees or independently
// registered commands. An idle tree contributes zero even if another root contains it.
type processTreeSampler struct{ ProcSampler }

func (s processTreeSampler) CPUUsage(roots []OwnedRoot, _ float64) (map[int]float64, bool) {
	owned := make(map[int]float64)
	for _, root := range roots {
		if root.retired || len(root.Members) != 0 || len(root.finished) != 0 {
			continue
		}
		token := root.Births[root.PID]
		birth, err := procgroup.ProcessBirth(root.PID)
		if err != nil || (token != "" && token != birth) {
			continue
		}
		usage, ok := s.ProcSampler.CPUUsage(root.PID)
		end, err := procgroup.ProcessBirth(root.PID)
		if !ok || err != nil || end != birth || usage.Fraction < 0 || math.IsNaN(usage.Fraction) || math.IsInf(usage.Fraction, 0) || (usage.Fraction > 0 && len(roots) > 1) {
			continue
		}
		if root.scope != nil {
			root.scope.descendants = usage.HasDescendant
		}
		owned[root.PID] = usage.Fraction
	}
	return owned, true
}
