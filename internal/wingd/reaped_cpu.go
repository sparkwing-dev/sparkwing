package wingd

import (
	"sync/atomic"
	"time"
)

type familyCustody struct {
	since  time.Time
	closed atomic.Bool
}

func (c *familyCustody) beganBy(birth time.Time) bool {
	return c != nil && !c.since.IsZero() && !birth.Before(c.since)
}

func (c *familyCustody) covers(birth time.Time) bool {
	return c.beganBy(birth) && !c.closed.Load()
}

type processLease struct {
	pid   int
	since time.Time
}

type reapedTransfer struct {
	seconds, unlinked float64
	uncertain, shared bool
}

type reapCensus struct {
	live  map[int]processCPUReading
	final map[processIdentity]commandExit
}

func (c reapCensus) lease(id processIdentity) (processLease, bool) {
	if id.pid <= 0 || id.startTicks == 0 {
		return processLease{}, false
	}
	if exit, ok := c.final[id]; ok {
		return processLease{exit.Owner, exit.HeldSince.UTC()}, true
	}
	row := c.live[id.pid]
	return processLease{row.owner, row.ownerSince.UTC()}, row.startTicks == id.startTicks
}

// safety: a reap transfers the child's lifetime CPU into its parent's counter. Debit the
// lifetime already observed at the closest parent that still has a reading.
func (c reapCensus) transfers(before map[int]processCPUReading) (map[processIdentity]reapedTransfer, float64) {
	debits := make(map[processIdentity]reapedTransfer)
	var unlinked float64
	for id, exit := range c.final {
		if c.live[id.pid].startTicks == id.startTicks {
			continue
		}
		linked := false
		for _, p := range exit.parentChain {
			if _, ok := c.lease(p); ok {
				t := debits[p]
				t.seconds += exit.Seconds + exit.reapedSeconds
				debits[p] = t
				linked = true
				break
			}
		}
		parents := exit.parentChain
		if !linked && id.pid != 1 && (len(parents) == 0 || parents[len(parents)-1].pid != 1) {
			// safety: any other parent's rollup could include this loss of ancestry.
			t := debits[id]
			t.unlinked = exit.Seconds + exit.reapedSeconds
			debits[id] = t
			unlinked += t.unlinked
		}
	}
	nearest := make(map[processIdentity]processIdentity)
	var path []processIdentity
	for pid, row := range before {
		if _, present := c.lease(processIdentity{pid, row.startTicks}); present {
			continue
		}
		p := processIdentity{row.parentPID, row.parentStartTicks}
		path = path[:0]
		for p.pid > 0 && p.startTicks != 0 {
			if _, present := c.lease(p); present {
				break
			}
			if known, found := nearest[p]; found {
				p = known
				break
			}
			prior := before[p.pid]
			if prior.startTicks != p.startTicks {
				p = processIdentity{}
				break
			}
			nearest[p] = processIdentity{}
			path = append(path, p)
			p = processIdentity{prior.parentPID, prior.parentStartTicks}
		}
		for _, id := range path {
			nearest[id] = p
		}
		if owner, found := c.lease(p); found {
			t := debits[p]
			t.seconds += row.cpuSeconds + row.reapedSeconds
			t.uncertain = t.uncertain || row.reapsUncertain || row.owner <= 0 || owner.pid <= 0
			t.shared = t.shared || owner != (processLease{row.owner, row.ownerSince.UTC()})
			debits[p] = t
		}
	}
	return debits, unlinked
}

func reapedCPUInterval(before, after map[int]processCPUReading, exits []commandExit, start, end time.Time, cores float64, roots []OwnedRoot) (map[processLease]float64, float64) {
	credits := make(map[processLease]float64)
	seconds := end.Sub(start).Seconds()
	if start.IsZero() || len(before) == 0 || seconds <= 0 || cores <= 0 {
		return credits, 0
	}
	c := reapCensus{after, make(map[processIdentity]commandExit)}
	for _, exit := range exits {
		if exit.StartTicks != 0 && exit.Finished.After(start) && !exit.Finished.After(end) {
			c.final[processIdentity{exit.PID, exit.StartTicks}] = exit
		}
	}
	debits, unlinked := c.transfers(before)
	leases := make(map[processLease]OwnedRoot, len(roots))
	for _, root := range roots {
		leases[processLease{root.PID, root.HeldSince.UTC()}] = root
	}
	partial := false
	var workloadOnly float64
	credit := func(id processIdentity, birth time.Time, owner int, since time.Time, children float64, exclusiveFamily bool, observedSince time.Time, terminal bool, registered *commandCounters) {
		t := debits[id]
		if id.startTicks == 0 || owner <= 0 || children <= 0 {
			return
		}
		lease := processLease{owner, since.UTC()}
		root := leases[lease]
		if !terminal {
			registered = root.registered[id.pid]
		}
		used := children - t.seconds - (unlinked - t.unlinked)
		var floor float64
		if registered != nil {
			if !registered.uncontested(start) || registered.FamilyUncertain && registered.inside(start) {
				partial = true
				return
			}
			floor = registered.Children
		}
		prior := before[id.pid]
		if t.uncertain {
			partial = partial || prior.startTicks != id.startTicks || children > prior.reapedSeconds
			return
		}
		if prior.startTicks == id.startTicks {
			if prior.reapsUncertain || (prior.owner != owner || !prior.ownerSince.Equal(since)) && !registered.inside(start) {
				partial = partial || children > prior.reapedSeconds
				return
			}
			floor = max(floor, prior.reapedSeconds)
		} else if birth.After(end) || (birth.Before(start) || birth.Before(since)) && !registered.inside(start) {
			return
		}
		used -= floor
		if used <= 0 || used > seconds*cores {
			return
		}
		if !terminal && !root.coversCPU(id.pid, birth, start) {
			return
		}
		if !t.shared && (root.treeOnly || exclusiveFamily || root.custody.covers(birth)) {
			if terminal {
				ownershipOf(roots).receipt(used / seconds)
			}
			credits[lease] += used / seconds
			return
		}
		partial = true
		if observedSince.IsZero() {
			observedSince = root.familyObservedSince
		}
		if !observedSince.IsZero() && !birth.Before(observedSince) && !birth.Before(since) {
			// safety: the family belongs to the workload, but a nested lease may own its child.
			if terminal {
				ownershipOf(roots).receipt(used / seconds)
			}
			workloadOnly += used / seconds
		}
	}
	for pid, row := range after {
		id := processIdentity{pid, row.startTicks}
		if _, terminal := c.final[id]; terminal || row.reapsUncertain {
			continue
		}
		prior := before[pid]
		if prior.startTicks == row.startTicks && (prior.parentPID != row.parentPID || prior.parentStartTicks != row.parentStartTicks) {
			continue
		}
		credit(id, row.birth, row.owner, row.ownerSince, row.reapedSeconds, false, time.Time{}, false, nil)
	}
	for id, exit := range c.final {
		if live := after[id.pid]; exit.familyUncertain || live.startTicks == id.startTicks && live.reapsUncertain {
			continue
		}
		credit(id, exit.Birth, exit.Owner, exit.HeldSince, exit.reapedSeconds, exit.exclusiveFamily, exit.familyObservedSince, true, exit.registered)
	}
	if partial {
		for _, root := range roots {
			if root.scope != nil {
				root.scope.partial = true
			}
		}
	}
	return credits, workloadOnly
}

// safety: a reap during the census can put the same child in its parent's counter and
// in a live row, or in neither. Keep the affected ancestors' own CPU readable.
func assignProcessCPUOwners(before, after, rows map[int]processCPUReading, roots []OwnedRoot, matchesBirth func(processCPUReading, string) bool) {
	unstable := make(map[int]bool)
	markParents := func(table map[int]processCPUReading, parent int, visited map[int]bool) {
		for parent > 0 && !visited[parent] {
			visited[parent], unstable[parent] = true, true
			parent = table[parent].parentPID
		}
	}
	moved := make(map[int]bool)
	for pid, row := range after {
		if old, found := before[pid]; !found || old.startTicks != row.startTicks || old.parentPID != row.parentPID {
			markParents(after, row.parentPID, moved)
		}
	}
	missing := make(map[int]bool)
	parents := make(map[int]int, len(after))
	for pid, row := range before {
		last, exists := after[pid]
		if !exists || row.startTicks != last.startTicks || row.parentPID != last.parentPID ||
			before[row.parentPID].startTicks != after[row.parentPID].startTicks {
			markParents(before, row.parentPID, missing)
			delete(rows, pid)
			continue
		}
		if _, read := rows[pid]; !read {
			markParents(before, row.parentPID, missing)
		}
		parents[pid] = row.parentPID
		if row.parentUncertain || last.parentUncertain {
			// safety: debugger and namespace-init adoption can cross a job boundary.
			parents[pid] = 0
			markParents(before, row.parentPID, missing)
			if reading, ok := rows[pid]; ok {
				reading.parentUncertain = true
				rows[pid] = reading
			}
		}
	}
	verified := verifiedRoots(roots, func(pid int, token string) bool {
		_, present := parents[pid]
		return present && (token == "" || matchesBirth(before[pid], token))
	})
	owners := ownedTreeOwners(parents, verified)
	scopes := make(map[int]*jobCPUScope, len(verified))
	since := make(map[int]time.Time, len(verified))
	for _, root := range verified {
		if row, ok := rows[root.PID]; ok && root.Births[root.PID] != "" {
			row.markAnchor(root, root.PID)
			rows[root.PID] = row
		}
		for _, pid := range root.Members {
			if row, ok := rows[pid]; ok && root.Births[pid] != "" {
				row.markAnchor(root, pid)
				rows[pid] = row
			}
		}
		since[root.PID] = root.HeldSince
		scopes[root.PID] = root.scope
		if root.scope != nil {
			if _, ok := rows[root.PID]; !ok {
				root.scope.partial = true
			}
			for _, pid := range root.Members {
				if _, ok := rows[pid]; !ok {
					root.scope.partial = true
				}
			}
		}
	}
	for pid, row := range rows {
		row.owner = owners[pid]
		row.ownerSince = since[row.owner]
		row.parentStartTicks = before[row.parentPID].startTicks
		row.reapsUncertain = row.reapsUncertain || unstable[pid]
		if scope := scopes[row.owner]; scope != nil && row.reapsUncertain {
			scope.partial = true
		}
		rows[pid] = row
	}
}
