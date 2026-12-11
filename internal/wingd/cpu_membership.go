package wingd

import "time"

// safety: a lease change invalidates inferred CPU, but a verified exit can still prove earlier usage.
type ownershipSample struct {
	membership   *familyCustody
	previous     *familyCustody
	receiptCores float64
}

func (d *Daemon) changeMembershipLocked(primaryPIDs ...int) {
	now := time.Now()
	if d.membership != nil {
		d.membership.closed.Store(true)
	}
	d.membership = &familyCustody{since: now}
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

func (s *ownershipSample) begin(previous **familyCustody) {
	if s == nil {
		*previous = nil
		return
	}
	s.previous, *previous = *previous, s.membership
	s.receiptCores = 0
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
