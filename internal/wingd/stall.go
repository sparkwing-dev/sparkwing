package wingd

import (
	"context"
	"math"
	"time"
)

const descendantStallWindowMultiplier = 4

func (d *Daemon) stallLoop(ctx context.Context) {
	t := time.NewTicker(d.cfg.stallInterval())
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.quit:
			return
		case <-t.C:
			d.stallTick()
		}
	}
}

type jobCPUScope struct {
	holder               *conn
	version              uint64
	partial, descendants bool
}

func (c *conn) resetStall() {
	c.stalled = false
	c.lowSince, c.lastCPU = time.Time{}, time.Time{}
}

func (c *conn) changedMeasurement() {
	c.measurementVersion++
	c.resetStall()
}

func (d *Daemon) stallTick() {
	d.mu.Lock()
	waiting := d.waiterCountLocked() > 0
	if !waiting {
		for c := range d.conns {
			c.resetStall()
		}
	}
	d.mu.Unlock()
	if !waiting {
		return
	}

	d.pollHost(false, min(d.cfg.stallInterval(), d.cfg.sampleInterval()))
	d.mu.Lock()
	defer d.mu.Unlock()
	waiting = d.waiterCountLocked() > 0
	for _, c := range d.byRun {
		if !waiting || c.role != roleHolder || d.orchestrationHolderWaitingLocked(c) {
			c.resetStall()
			continue
		}
		window := d.cfg.stallWindow()
		if c.stallTree {
			window *= descendantStallWindowMultiplier
		}
		c.stalled = !c.lowSince.IsZero() && c.lastCPU.Sub(c.lowSince) >= window
	}
}

func (d *Daemon) stallSampleMaxAge() time.Duration {
	return 2 * min(d.cfg.sampleInterval(), d.cfg.stallInterval())
}

func (d *Daemon) reportsStall(c *conn, at time.Time) bool {
	age := at.Sub(c.lastCPU)
	if c.observedMembership != d.membership || !c.stalled || age < 0 || age > d.stallSampleMaxAge() || c.stallPID <= 0 || c.stallBirth == "" {
		return false
	}
	birth, err := admissionProcessBirth(c.stallPID)
	return err == nil && birth == c.stallBirth
}

func (d *Daemon) recordJobCPU(roots []OwnedRoot, byRoot map[int]float64, at time.Time) map[int]float64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	pids := d.measurementPIDsLocked()
	byJob := make(map[int]float64, len(pids))
	seen := make(map[*conn]bool, len(pids))
	waiting := d.waiterCountLocked() > 0
	maxGap := d.stallSampleMaxAge()
	for _, root := range roots {
		scope := root.scope
		if scope == nil {
			continue
		}
		c := scope.holder
		used, measured := byRoot[root.PID]
		if root.ownership.stale() || !measured || !(used >= 0 && used < math.Inf(1)) || scope.partial || pids[c] != root.PID || !c.startAt.Equal(root.HeldSince) || c.measurementVersion != scope.version {
			continue
		}
		for _, exit := range root.finished {
			if !exit.HeldSince.Equal(root.HeldSince) {
				measured = false
				break
			}
		}
		if !measured {
			continue
		}
		byJob[root.PID] = used
		seen[c] = true
		if c.observedMembership != d.membership {
			c.resetStall()
		}
		c.observedMembership = d.membership
		c.observedVersion = scope.version
		if !waiting || used >= d.cfg.stallCPUFraction() || d.orchestrationHolderWaitingLocked(c) {
			c.resetStall()
			continue
		}
		if c.lowSince.IsZero() || !at.After(c.lastCPU) || at.Sub(c.lastCPU) > maxGap {
			c.lowSince = at
			c.stalled = false
		}
		c.lastCPU, c.stallTree = at, scope.descendants || len(root.Members) > 0
		c.stallPID, c.stallBirth = root.PID, root.Births[root.PID]
	}
	for _, c := range d.byRun {
		if !seen[c] {
			c.resetStall()
		}
	}
	return byJob
}

func (d *Daemon) orchestrationHolderWaitingLocked(holder *conn) bool {
	if holder.ownerRunID != "" || holder.resources.Cores > 0 || holder.resources.MemoryBytes > 0 {
		return false
	}
	for c := range d.conns {
		if c.role == roleWaiter && c.ownerRunID == holder.runID {
			return true
		}
	}
	return false
}
