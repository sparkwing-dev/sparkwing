package wingd

import "time"

// safety: a lease change invalidates inferred CPU, but a verified exit can still prove earlier usage.
type cpuMembership struct {
	familyCustody
	coverage *familyCustody
}

type membershipChange bool

const (
	coverageRevoked   membershipChange = false
	coveragePreserved membershipChange = true
)

type ownershipSample struct {
	membership     *cpuMembership
	previous       *cpuMembership
	receiptCores   float64
	continued      map[int]float64
	assigned       map[int]float64
	continuedCores float64
}

func (d *Daemon) changeMembershipLocked(change membershipChange, primaryPIDs ...int) {
	now := time.Now()
	var coverage *familyCustody
	if d.membership != nil {
		d.membership.closed.Store(true)
		coverage = d.membership.coverage
		if change == coverageRevoked {
			coverage.closed.Store(true)
			coverage = nil
		}
	}
	if coverage == nil {
		coverage = &familyCustody{since: now}
	}
	d.membership = &cpuMembership{familyCustody: familyCustody{since: now}, coverage: coverage}
	for _, pid := range primaryPIDs {
		if pid <= 0 {
			continue
		}
		for _, ticket := range d.admissionTickets {
			cmd := ticket.Commands[pid]
			if !ticket.Active || cmd.Counters == nil {
				continue
			}
			updated := *cmd.Counters
			updated.PrimaryChanged = now
			cmd.Counters = &updated
			ticket.Commands[pid] = cmd
		}
	}
}

func ownershipOf(roots []OwnedRoot) *ownershipSample {
	if len(roots) == 0 {
		return nil
	}
	return roots[0].ownership
}

func (s *ownershipSample) begin(previous **cpuMembership) {
	if s == nil {
		*previous = nil
		return
	}
	s.previous, *previous = *previous, s.membership
	s.receiptCores, s.continuedCores = 0, 0
	s.continued, s.assigned = nil, nil
}

func (s *ownershipSample) stale() bool {
	return s != nil && s.membership.closed.Load()
}

func (s *ownershipSample) receipt(cores float64) {
	if s != nil {
		s.receiptCores += cores
	}
}

func (root OwnedRoot) coversCPU(pid int, birth, start time.Time) bool {
	s := root.ownership
	if s == nil {
		return true
	}
	if !s.stale() {
		if root.uncertainFamilySince.After(start) && birth.Before(root.uncertainFamilySince) && root.PID != pid && root.registered[pid] == nil {
			if root.scope != nil {
				root.scope.partial = true
			}
			return false
		}
		switch {
		case s.previous == s.membership, !birth.Before(s.membership.since), root.custody.covers(birth):
			return true
		case root.leaseRoot && pid == root.PID && !root.HeldSince.After(start):
			return true
		case root.registered[pid].uncontested(start):
			return true
		}
	}
	if root.scope != nil {
		root.scope.partial = true
	}
	return false
}

type commandCounters struct {
	FamilyUncertain bool      `json:"family_uncertain,omitempty"`
	PrimaryChanged  time.Time `json:"primary_changed,omitzero"`
	At              time.Time `json:"at"`
	Self            float64   `json:"self"`
	Children        float64   `json:"children"`
}

func (c *commandCounters) uncontested(start time.Time) bool {
	return c != nil && !c.PrimaryChanged.After(start)
}

func (c *commandCounters) inside(start time.Time) bool { return c != nil && !c.At.Before(start) }

func (c *commandCounters) selfDelta(current, delta float64) float64 {
	if c == nil {
		return delta
	}
	return min(delta, max(0, current-c.Self))
}

func readCommandExit(pid int, birth string) (commandExit, error) {
	return readCommandCPU(pid, birth, true)
}

func (s *ownershipSample) continuous() bool {
	return s != nil && s.previous != nil && s.previous.coverage == s.membership.coverage && !s.membership.coverage.closed.Load()
}

func (s *ownershipSample) retainedCores() float64 {
	if s.continuous() {
		return s.receiptCores + s.continuedCores
	}
	return s.receiptCores
}

// safety: a new claim can move a process between jobs while its original ancestor still
// covers it for the machine. Every link back to that ancestor must survive both censuses.
func (s *ownershipSample) measureContinuing(before, after map[int]processCPUReading, exits []commandExit, start, end time.Time, cores float64) {
	if !s.continuous() || len(before) == 0 || !end.After(start) || cores <= 0 {
		return
	}
	continuing := make(map[int]bool)
	var covered func(int) bool
	covered = func(pid int) bool {
		if known, ok := continuing[pid]; ok {
			return known
		}
		continuing[pid] = false
		old, now := before[pid], after[pid]
		if old.owner <= 0 || now.owner <= 0 || old.startTicks == 0 || old.startTicks != now.startTicks {
			return false
		}
		if old.anchor {
			continuing[pid] = now.anchor
		} else if old.parentPID > 0 && old.parentPID == now.parentPID && old.parentStartTicks != 0 && old.parentStartTicks == now.parentStartTicks && old.parentStartTicks == before[old.parentPID].startTicks {
			continuing[pid] = covered(old.parentPID)
		}
		return continuing[pid]
	}
	for _, exit := range exits {
		if exit.Finished.After(start) && !exit.Finished.After(end) && after[exit.PID].startTicks == exit.StartTicks {
			continuing[exit.PID] = false
		}
	}
	seconds := end.Sub(start).Seconds()
	for pid, now := range after {
		old := before[pid]
		used := (now.cpuSeconds - old.cpuSeconds) / seconds
		if !(used > 0 && used <= cores) || !covered(pid) {
			continue
		}
		if s.continued == nil {
			s.continued = make(map[int]float64)
			s.assigned = make(map[int]float64)
		}
		s.continued[pid] = used
		s.continuedCores += used
	}
}

func (s *ownershipSample) assignLive(pid, owner int, cores float64) {
	if s != nil && s.continued[pid] > 0 {
		s.assigned[owner] += min(s.continued[pid], cores)
	}
}

func (s *ownershipSample) unassignedCores(byRoot map[int]float64) float64 {
	if !s.continuous() || s.previous == s.membership && !s.stale() {
		return 0
	}
	unassigned := s.continuedCores
	for owner, cores := range s.assigned {
		unassigned -= min(byRoot[owner], cores)
	}
	return max(0, unassigned)
}

func liveCPUReadings(processes map[int]ownedProcess, owners map[processIdentity]int, roots []OwnedRoot) map[int]processCPUReading {
	rows := make(map[int]processCPUReading, len(owners))
	for id, owner := range owners {
		p := processes[id.pid]
		rows[id.pid] = processCPUReading{startTicks: id.startTicks, parentPID: p.parentPID, parentStartTicks: processes[p.parentPID].identity.startTicks, owner: owner, cpuSeconds: p.cpuSeconds}
	}
	for _, root := range roots {
		for pid, token := range root.Births {
			if row, ok := rows[pid]; ok && token != "" && processes[pid].birthToken() == token {
				row.anchor = true
				rows[pid] = row
			}
		}
	}
	return rows
}
