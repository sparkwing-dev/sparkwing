package wingd

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/wingd/journal"
)

func TestGrantJournalReplaysCommittedCapacity(t *testing.T) {
	store := &admissionMemoryStore{}
	d := newHTTPAdmissionTest(t, store)
	dir := t.TempDir()
	d.journal = journal.NewWriter(dir, 1, nil)
	submit := func(id string, charge float64) AdmissionHTTPState {
		return admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, id, charge)))
	}
	// A two-core budget caps a host whose idle headroom is eight cores.
	d.applyHeadroomSample(attributionHost(8, 0), nil, true)
	store.fail = true
	response := admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "rolled-back", 1))
	store.fail = false
	if response.Code < 500 {
		t.Fatalf("failed save returned %d", response.Code)
	}

	holder := submit("holder", 2)
	for _, id := range []string{"a", "b"} {
		if state := submit(id, 1); state.Queued == nil {
			t.Fatalf("%s: %+v", id, state)
		}
	}
	admissionResponse(t, admissionHTTPCall(t, d, http.MethodDelete, "/requests/"+holder.ID, nil))
	submit("b", 1)
	if row := queueRow(t, queueState(t, d), "cores"); row.Held != 2 || row.Available != 0 {
		t.Fatalf("queue after both promotions: %+v", row)
	}
	d.journal.Close()
	records, _, err := journal.ReadWithStats(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		id            string
		before, after float64
	}{{"holder", 2, 0}, {"a", 2, 1}, {"b", 1, 0}}
	grants := 0
	var sequence, revision float64
	for _, record := range records {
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
}

func TestRefusalUsesTheLedgerMillicoreBoundary(t *testing.T) {
	d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
	d.applyHeadroomSample(attributionHost(2, 1.04), nil, true)
	memory := admissionTestInput(t, "memory", 0)
	memory.Request.Resources.MemoryBytes = 1
	admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", memory))
	exact := admissionTestInput(t, "exact", .960)
	got := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", exact))
	if got.Grant == nil {
		t.Fatalf("exact fit: %+v", got)
	}
	admissionResponse(t, admissionHTTPCall(t, d, http.MethodDelete, "/requests/"+got.ID, nil))
	over := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "over", .961)))
	if over.Queued == nil || !strings.Contains(over.Queued.BlockingReason, "0.96 available") {
		t.Fatalf("one millicore over: %+v", over.Queued)
	}
	state := queueState(t, d)
	if len(state.Waiters) != 1 || !strings.Contains(state.Waiters[0].BlockingReason, "0.96 available") {
		t.Fatalf("queue: %+v", state.Waiters)
	}
}

func TestRegisteredCommandRetainsOneLeaseAcrossRestart(t *testing.T) {
	store := &admissionMemoryStore{}
	d := newHTTPAdmissionTest(t, store)
	input := admissionTestInput(t, "first", 1)
	first := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", input))
	second := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "second", 1)))
	command := map[string]any{"pid": input.RootPID, "process_birth": input.ProcessBirth}
	register := func(d *Daemon, id string) int {
		return admissionHTTPCall(t, d, http.MethodPost, "/requests/"+id+"/command", command).Code
	}
	store.fail = true
	if code := register(d, first.ID); code != http.StatusServiceUnavailable || len(d.admissionTickets[first.ID].Commands) != 0 {
		t.Fatalf("failed command registration returned %d with commands %v", code, d.admissionTickets[first.ID].Commands)
	}
	store.fail = false
	changed, revision := d.admissionChanged, d.admissionRevision
	if code := register(d, first.ID); code != http.StatusOK {
		t.Fatal(code)
	}
	if d.admissionChanged != changed || d.admissionRevision != revision {
		t.Fatal("command registration woke admission waiters")
	}
	restarted := newHTTPAdmissionTest(t, store)
	if restarted.admissionTickets[first.ID].Commands[input.RootPID].Birth != input.ProcessBirth {
		t.Fatal("restart lost the registered command")
	}
	if code := register(restarted, second.ID); code != http.StatusConflict {
		t.Fatalf("registering the same command on two leases returned %d", code)
	}
}
