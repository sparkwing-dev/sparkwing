package wingd

import (
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/admission"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func (d *Daemon) routeLocked(events []admission.Event) []delivery {
	var out []delivery
	queueChanged := false
	queue := append([]admission.Event(nil), events...)
	for len(queue) > 0 {
		ev := queue[0]
		queue = queue[1:]
		switch ev.Kind {
		case admission.EventGranted, admission.EventPromoted:
			if ev.Kind == admission.EventPromoted {
				queueChanged = true
			}
			d.leaseRun[ev.Lease] = ev.RequestID
			c := d.byRun[ev.RequestID]
			if c == nil {
				more, err := d.ledger.Release(ev.Lease)
				if err == nil {
					queue = append(queue, more...)
				}
				continue
			}
			lease, _ := d.ledger.LeaseByID(ev.Lease)
			now := d.now()
			wait := int64(0)
			if !c.startAt.IsZero() {
				wait = now.Sub(c.startAt).Milliseconds()
			}
			room := ev.Capacity
			grantData := map[string]any{
				"backfill": ev.BackfillCount > 0, "lease_id": ev.Lease,
				"headroom_before_cores":  float64(room.Before.MilliCores) / 1000,
				"headroom_after_cores":   float64(room.After.MilliCores) / 1000,
				"headroom_before_memory": room.Before.MemoryBytes,
				"headroom_after_memory":  room.After.MemoryBytes,
				"external_cores":         d.externalCores, "external_memory": d.externalMem,
				"ledger_sequence": ev.Seq, "admission_revision": d.admissionRevision + 1,
			}
			grantData["budget_cores"] = float64(room.BudgetMilliCores) / 1000
			grantData["applied_headroom_cores"] = float64(room.HeadroomMilliCores) / 1000
			grantData["charged_cores"] = float64(room.ChargeMilliCores) / 1000
			if c.finalizable {
				d.recordWindow(now, admissionEvent{Kind: eventGrant, WaitMS: wait}, c, grantData)
			} else {
				grantData["wait_ms"] = wait
				d.recordJournal("grant", c, grantData)
			}
			c.role = roleHolder
			c.leaseID = ev.Lease
			c.startAt = now
			c.holdSampledMS = 0
			c.holdSaturatedMS = 0
			c.contended = false
			c.contentionReason = ""
			d.leaseCharge[ev.Lease] = c.resources
			if d.cfg.Budget.Enforcing() && c.finalizable && c.pid > 0 {
				d.stageEnforcementLocked(c, ev.RequestID, ev.Lease)
			}
			soleUnderLoad := d.soleRunUnderLoadLocked(c)
			grant := &wingwire.Grant{
				RunID:      ev.RequestID,
				LeaseToken: lease.Token,
				Resources:  c.resources,
			}
			if soleUnderLoad {
				grant.SoleRunUnderLoad = true
				grant.ExternalCores = d.externalCores
			}
			out = append(out, delivery{c, grant})
		case admission.EventQueued:
			if c := d.byRun[ev.RequestID]; c != nil {
				snap := d.ledger.Snapshot()
				queued := &wingwire.Queued{
					RunID:          ev.RequestID,
					Position:       ev.Position + 1,
					QueueLength:    d.waiterCountLocked(),
					BlockingReason: d.hostBlockingReasonLocked(c, snap),
				}
				resource := queueBlockerResource(queued.BlockingReason)
				d.recordJournal("queued", c, map[string]any{"position": queued.Position, "resource": resource, "blocking_reason": queued.BlockingReason, "blocker": queueBlocker(snap, resource, ev.RequestID)})
				out = append(out, delivery{c, queued})
			}
		case admission.EventBackfilled:
			owner := d.byRun[ev.RequestID]
			if owner == nil {
				owner = &conn{runID: ev.RequestID}
			}
			d.recordWindow(d.now(), admissionEvent{Kind: eventBackfill, BackfillCount: ev.BackfillCount}, owner, map[string]any{"bypassed_by": ev.BypassedBy})
		case admission.EventReprioritized:
			queueChanged = true
		case admission.EventReleased:
			d.recordJournal("release", &conn{runID: ev.RequestID}, map[string]any{"lease_id": ev.Lease})
			queueChanged = true
			delete(d.leaseRun, ev.Lease)
			delete(d.leaseCharge, ev.Lease)
		}
	}
	if queueChanged {
		out = append(out, d.waiterDeliveriesLocked()...)
	}
	d.captureAdmissionDeliveriesLocked(out)
	return out
}

func queueBlockerResource(reason string) string {
	if strings.Contains(reason, "cores") {
		return "cores"
	}
	if strings.Contains(reason, "memory") {
		return "memory"
	}
	return ""
}

func queueBlocker(snap admission.Snapshot, resource, runID string) string {
	if resource == "" {
		return ""
	}
	for i, waiter := range snap.Waiters {
		if waiter.RequestID == runID {
			for j := i - 1; j >= 0; j-- {
				if waiterUsesResource(snap.Waiters[j], resource) {
					return snap.Waiters[j].RequestID
				}
			}
			break
		}
	}
	for _, lease := range snap.Leases {
		switch resource {
		case "cores":
			if lease.MilliCores > 0 {
				return lease.RequestID
			}
		case "memory":
			if lease.MemoryBytes > 0 {
				return lease.RequestID
			}
		}
	}
	return ""
}

func waiterUsesResource(waiter admission.WaiterState, resource string) bool {
	switch resource {
	case "cores":
		return waiter.MilliCores > 0
	case "memory":
		return waiter.MemoryBytes > 0
	}
	return false
}

func (d *Daemon) waiterDeliveriesLocked() []delivery {
	snap := d.ledger.Snapshot()
	qlen := len(snap.Waiters)
	out := make([]delivery, 0, qlen)
	for i, waiter := range snap.Waiters {
		c := d.byRun[waiter.RequestID]
		if c == nil {
			continue
		}
		out = append(out, delivery{c, &wingwire.Queued{
			RunID:          waiter.RequestID,
			Position:       waiterPosition(snap.Waiters[:i], waiter) + 1,
			QueueLength:    qlen,
			BlockingReason: d.hostBlockingReasonLocked(c, snap),
		}})
	}
	return out
}

func waiterPosition(earlier []admission.WaiterState, waiter admission.WaiterState) int {
	n := 0
	for _, prev := range earlier {
		if prev.MilliCores > 0 && waiter.MilliCores > 0 || prev.MemoryBytes > 0 && waiter.MemoryBytes > 0 {
			n++
		}
	}
	return n
}

func (d *Daemon) waiterCountLocked() int {
	return len(d.ledger.Snapshot().Waiters)
}

func (d *Daemon) soleRunUnderLoadLocked(c *conn) bool {
	return c.finalizable && d.headroomInit &&
		c.resources.Cores > 0 && c.resources.Cores > d.appliedCores
}
