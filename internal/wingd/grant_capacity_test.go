package wingd

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/admission"

	"github.com/sparkwing-dev/sparkwing/internal/wingd/journal"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func TestGrantJournalReplaysCommittedCapacity(t *testing.T) {
	store := &admissionMemoryStore{}
	d := newHTTPAdmissionTest(t, store)
	now := d.now()
	d.cfg.Now = func() time.Time { return now }
	dir := t.TempDir()
	d.journal = journal.NewWriter(dir, 1, nil)
	t.Cleanup(d.journal.Close)
	submit := func(id string, charge float64) AdmissionHTTPState {
		input := admissionTestInput(t, id, charge)
		input.Request.Resources.MemoryBytes = int64(charge * 64)
		return admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", input))
	}
	d.applyHeadroomSample(attributionHost(8, 0), nil, true)
	store.fail = true
	response := admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "rolled-back", 1))
	store.fail = false
	if response.Code < 500 {
		t.Fatalf("failed save returned %d", response.Code)
	}

	holder := submit("holder", 2)
	for _, id := range []string{"a", "b", "c"} {
		if state := submit(id, 1); state.Queued == nil {
			t.Fatalf("%s: %+v", id, state)
		}
	}
	now = now.Add(queueEventRefreshInterval)
	store.fail = true
	response = admissionHTTPCall(t, d, http.MethodDelete, "/requests/"+holder.ID, nil)
	store.fail = false
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("failed release returned %d", response.Code)
	}
	released := admissionResponse(t, admissionHTTPCall(t, d, http.MethodDelete, "/requests/"+holder.ID, nil))
	if released.State != "released" {
		t.Fatalf("release: %+v", released)
	}
	replay := submit("b", 1)
	if replay.Grant == nil || replay.State != "granted" || replay.Revision != released.Revision {
		t.Fatalf("idempotent replay: %+v", replay)
	}
	queue := queueState(t, d)
	if row := queueRow(t, queue, "cores"); row.Held != 2 || row.Available != 0 {
		t.Fatalf("queue after both promotions: %+v", row)
	}
	d.journal.Close()
	records, _, err := journal.ReadWithStats(dir)
	if err != nil {
		t.Fatal(err)
	}
	const memoryBudget = 8 << 30
	want := []struct {
		id                        string
		before, after, charge     float64
		memoryBefore, memoryAfter float64
	}{
		{"holder", 2, 0, 2, memoryBudget, memoryBudget - 128},
		{"a", 2, 1, 1, memoryBudget, memoryBudget - 64},
		{"b", 1, 0, 1, memoryBudget - 64, memoryBudget - 128},
	}
	grants := 0
	var transitions []string
	var sequence, revision float64
	for _, record := range records {
		switch record.Kind {
		case "queued", "release", "grant":
			transitions = append(transitions, record.Kind+"/"+record.RunID)
		}
		if record.Kind != "grant" {
			continue
		}
		if grants >= len(want) {
			t.Fatalf("unexpected grant: %+v", record)
		}
		w := want[grants]
		if record.RunID != w.id || record.Data["headroom_before_cores"] != w.before || record.Data["headroom_after_cores"] != w.after {
			t.Fatalf("grant %d: %+v, want %+v", grants, record, w)
		}
		for field, value := range map[string]float64{
			"budget_cores": 2, "applied_headroom_cores": 8, "charged_cores": w.charge,
			"headroom_before_memory": w.memoryBefore, "headroom_after_memory": w.memoryAfter,
		} {
			if record.Data[field] != value {
				t.Errorf("%s %s = %v, want %v", w.id, field, record.Data[field], value)
			}
		}
		seq, okSeq := record.Data["ledger_sequence"].(float64)
		rev, okRev := record.Data["admission_revision"].(float64)
		if !okSeq || !okRev || seq <= sequence || rev < revision || grants == 2 && rev != revision {
			t.Fatalf("grant order: %+v", record)
		}
		sequence, revision = seq, rev
		grants++
	}
	if grants != len(want) {
		t.Fatalf("recorded %d grants, want %d", grants, len(want))
	}
	if float64(queue.AdmissionRevision) != revision {
		t.Fatalf("queue revision %d, last grant revision %.0f", queue.AdmissionRevision, revision)
	}
	wantTransitions := []string{"grant/holder", "queued/a", "queued/b", "queued/c", "release/holder", "grant/a", "grant/b", "queued/c"}
	if !slices.Equal(transitions, wantTransitions) {
		t.Fatalf("journal transitions %v, want %v", transitions, wantTransitions)
	}
}

func TestGrantJournalReportsExceptionalCharges(t *testing.T) {
	for _, tc := range []struct {
		name                                    string
		mode                                    admission.Mode
		prior, requested, before, after, charge float64
	}{
		{name: "burst", mode: admission.ModeAuto, prior: 1.75, requested: .5, before: .25, charge: .5},
		{name: "semaphore only", requested: 1, before: 2, after: 2},
		{name: "mode off", mode: admission.ModeOff, requested: 1, before: 2, after: 2},
		{name: "clamped", requested: 4, before: 2, charge: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
			if tc.mode != "" {
				d.cfg.AdmissionPolicy = &AdmissionPolicy{Mode: tc.mode, Scheduling: admission.AutoPolicy()}
				d.ledger.SetSchedulingPolicy(d.cfg.AdmissionPolicy.Scheduling)
			}
			dir := t.TempDir()
			d.journal = journal.NewWriter(dir, 1, nil)
			t.Cleanup(d.journal.Close)
			if tc.prior > 0 {
				got := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "prior", tc.prior)))
				if got.Grant == nil {
					t.Fatalf("prior reservation: %+v", got)
				}
			}
			input := admissionTestInput(t, "target", tc.requested)
			switch tc.name {
			case "burst":
				input.Request.ExpectedP99MS, input.Request.SampleCount = 100, 3
			case "semaphore only":
				input.Request.SemaphoresOnly = true
				input.Request.Semaphores = []wingwire.SemaphoreClaim{{Name: "deploy", Capacity: 1, Cost: 1}}
			case "clamped":
				input.Request.CostSource = wingwire.CostSourceDefault
			}
			got := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", input))
			if got.Grant == nil {
				t.Fatalf("grant: %+v", got)
			}
			d.journal.Close()
			records, _, err := journal.ReadWithStats(dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, record := range records {
				if record.Kind != "grant" || record.RunID != "target" {
					continue
				}
				if record.Data["headroom_before_cores"] != tc.before || record.Data["headroom_after_cores"] != tc.after || record.Data["charged_cores"] != tc.charge {
					t.Fatalf("grant data: %v, want before %v, after %v, charge %v", record.Data, tc.before, tc.after, tc.charge)
				}
				if record.Data["headroom_before_memory"] != record.Data["headroom_after_memory"] {
					t.Fatalf("CPU-only grant changed memory availability: %v", record.Data)
				}
				return
			}
			t.Fatal("missing target grant")
		})
	}
}
