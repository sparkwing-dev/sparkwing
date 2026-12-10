package wingd

import (
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/userconfig"
	"github.com/sparkwing-dev/sparkwing/internal/wingd/journal"
)

func (d *Daemon) recordJournal(kind string, c *conn, data map[string]any) {
	decision := c != nil && (kind == "queued" || kind == "grant")
	if decision {
		if data == nil {
			data = make(map[string]any)
		}
		data["admission_revision"] = d.admissionRevision + 1
		if kind == "queued" {
			data["budget_cores"] = d.budgetCores
		}
		appliedExternal := d.externalCores
		if d.cfg.Budget.IgnoreExternal {
			appliedExternal = 0
		}
		data["applied_external_cores"] = appliedExternal
		data["reserved_cores"] = d.reservedCores
		data["unresolved_cores"] = d.unresolvedCores
		if !d.headroomAt.IsZero() {
			data["sample_at"] = d.headroomAt.UTC()
		}
		if kind == "queued" {
			data["wait_ms"] = max(int64(0), d.now().Sub(c.startAt).Milliseconds())
		}
		d.stageAdmissionRunEvent(c.runID, kind, data)
	}
	if d.journal == nil {
		return
	}
	r := journal.Record{Kind: kind, Data: data}
	if c != nil {
		r.RunID, r.DisplayRunID, r.Pipeline, r.Repo, r.PID = c.runID, c.displayRunID, c.pipeline, c.repo, c.pid
		if r.RunID == "" {
			r.RunID = c.journalRunID
		}
		if c.ownerRunID != "" {
			if r.Data == nil {
				r.Data = make(map[string]any)
			}
			r.Data["owner_run_id"] = c.ownerRunID
		}
	}
	changedSample := kind == "headroom_sample" && data["changed"] == true
	if changedSample {
		data["admission_revision"] = d.admissionRevision + 1
	}
	if decision || changedSample {
		d.admissionJournal = append(d.admissionJournal, r)
		return
	}
	d.journal.Enqueue(r)
}

func journalBudget(b userconfig.Budget) map[string]any {
	return map[string]any{"cores": b.Cores, "cores_fraction": b.CoresFraction, "memory_bytes": b.MemoryBytes, "memory_fraction": b.MemoryFraction, "enforce": b.Enforce, "ignore_external": b.IgnoreExternal, "raw": b.Raw}
}

func journalPolicy(p AdmissionPolicy) map[string]any {
	s := p.Scheduling
	scheduling := map[string]any{"aging_every": s.AgingEvery, "burst": map[string]any{"max_cores": s.Burst.MaxCores, "max_p99": s.Burst.MaxP99, "min_samples": s.Burst.MinSamples}}
	if len(s.BackfillDelay) > 0 {
		scheduling["backfill_delay"] = s.BackfillDelay
	}
	if len(s.ClassWeight) > 0 {
		scheduling["class_weight"] = s.ClassWeight
	}
	return map[string]any{
		"mode":       p.Mode,
		"scheduling": scheduling,
	}
}

func (d *Daemon) recordWindow(now time.Time, ev admissionEvent, c *conn, data map[string]any) {
	d.events.record(now, ev)
	if data == nil {
		data = map[string]any{}
	}
	if ev.Key != "" {
		data["key"] = ev.Key
	}
	if ev.Kind == eventGrant {
		data["wait_ms"] = ev.WaitMS
	}
	if ev.BackfillCount != 0 {
		data["backfill_count"] = ev.BackfillCount
	}
	d.recordJournal(ev.Kind, c, data)
}
