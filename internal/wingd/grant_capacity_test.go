package wingd

import (
	"net/http"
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
	// safety: Exercise a host whose idle headroom exceeds the machine budget.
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
