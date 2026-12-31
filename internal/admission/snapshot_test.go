package admission

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func jsonRoundTrip(t *testing.T, snap Snapshot) Snapshot {
	t.Helper()
	data, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded Snapshot
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return decoded
}

func restoreRoundTrip(t *testing.T, l *Ledger) *Ledger {
	t.Helper()
	snap := l.Snapshot()
	restored, err := Restore(jsonRoundTrip(t, snap), sequentialTokens())
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if got := restored.Snapshot(); !reflect.DeepEqual(snap, got) {
		t.Fatalf("restored snapshot differs:\n got %+v\nwant %+v", got, snap)
	}
	return restored
}

func busyLedger(t *testing.T) (*Ledger, Lease, Lease) {
	t.Helper()
	l := testLedger(t, 4, 1024)
	parent := mustGrant(t, l, Request{ID: "parent", Cores: 1.5, MemoryBytes: 256})
	other := mustGrant(t, l, Request{ID: "other", Cores: 0.5})
	mustGrant(t, l, Request{ID: "memory-holder", MemoryBytes: 1})
	mustQueue(t, l, Request{ID: "waiter-1", Cores: 4})
	mustQueue(t, l, Request{ID: "waiter-2", Cores: 4, MemoryBytes: 64})
	if _, err := l.SetHeadroom(3, 512); err != nil {
		t.Fatalf("SetHeadroom: %v", err)
	}
	return l, parent, other
}

func TestSnapshotRoundTrip_EmptyLedger(t *testing.T) {
	restoreRoundTrip(t, testLedger(t, 4, 1024))
}

func TestSnapshotRoundTrip_BusyLedger(t *testing.T) {
	l, _, _ := busyLedger(t)
	restoreRoundTrip(t, l)
}

func TestSnapshot_IsRepeatable(t *testing.T) {
	l, _, _ := busyLedger(t)
	if !reflect.DeepEqual(l.Snapshot(), l.Snapshot()) {
		t.Fatal("two snapshots of an unchanged ledger differ")
	}
}

func TestRestore_LedgerContinuesExactlyWhereSnapshotLeftOff(t *testing.T) {
	l, parent, other := busyLedger(t)
	lastSeq := l.Snapshot().EventSeq
	restored := restoreRoundTrip(t, l)

	if got, ok := restored.LeaseByID(parent.ID); !ok || got != parent {
		t.Fatalf("lease after restore = (%+v, %v), want %+v", got, ok, parent)
	}

	events := mustRelease(t, restored, other.ID)
	wantKinds(t, events, EventReleased)
	if events[0].Seq != lastSeq+1 {
		t.Fatalf("first post-restore event seq = %d, want %d", events[0].Seq, lastSeq+1)
	}

	events = mustRelease(t, restored, parent.ID)
	wantKinds(t, events, EventReleased)

	events, err := restored.SetHeadroom(4, 1024)
	if err != nil {
		t.Fatalf("SetHeadroom: %v", err)
	}
	wantKinds(t, events, EventPromoted)
	if events[0].RequestID != "waiter-1" {
		t.Fatalf("promoted %q, want waiter-1", events[0].RequestID)
	}
	snap := restored.Snapshot()
	if len(snap.Waiters) != 1 || snap.Waiters[0].RequestID != "waiter-2" {
		t.Fatalf("remaining waiters = %+v, want only waiter-2", snap.Waiters)
	}
}

func TestRestore_MintedLeaseIDsDoNotCollide(t *testing.T) {
	l := testLedger(t, 4, 0)
	first := mustGrant(t, l, Request{ID: "a", Cores: 1})
	restored := restoreRoundTrip(t, l)
	second := mustGrant(t, restored, Request{ID: "b", Cores: 1})
	if second.ID == first.ID {
		t.Fatalf("restored ledger reused lease id %s", first.ID)
	}
}

func TestRestore_RejectsCorruptSnapshots(t *testing.T) {
	cases := []struct {
		name    string
		corrupt func(snap *Snapshot)
	}{
		{"negative total cores", func(s *Snapshot) { s.TotalMilliCores = -1 }},
		{"negative headroom", func(s *Snapshot) { s.HeadroomMilliCores = -1 }},
		{"lease with empty request id", func(s *Snapshot) { s.Leases[0].RequestID = "" }},
		{"lease with negative cores", func(s *Snapshot) { s.Leases[0].MilliCores = -1 }},
		{"lease with empty token", func(s *Snapshot) { s.Leases[0].Token = "" }},
		{"duplicate lease id", func(s *Snapshot) { s.Leases[1].ID = s.Leases[0].ID }},
		{"duplicate token", func(s *Snapshot) { s.Leases[1].Token = s.Leases[0].Token }},
		{"holder appears twice", func(s *Snapshot) { s.Leases[1].RequestID = s.Leases[0].RequestID }},
		{"lease seq above counter", func(s *Snapshot) { s.Leases[0].Seq = s.LeaseSeq + 1 }},
		{"lease seq reused", func(s *Snapshot) { s.Leases[1].Seq = s.Leases[0].Seq }},
		{"waiter with empty id", func(s *Snapshot) { s.Waiters[0].RequestID = "" }},
		{"waiter duplicating a holder", func(s *Snapshot) { s.Waiters[0].RequestID = "parent" }},
		{"waiter above total cores", func(s *Snapshot) { s.Waiters[0].MilliCores = s.TotalMilliCores + 1 }},
		{"waiter above total memory", func(s *Snapshot) { s.Waiters[1].MemoryBytes = s.TotalMemoryBytes + 1 }},
		{"waiter arrival above counter", func(s *Snapshot) { s.Waiters[1].Arrival = s.ArrivalSeq + 1 }},
		{"owned waiter with zero owner rank", func(s *Snapshot) {
			s.Waiters[0].OwnerID = "parent"
			s.Waiters[0].OwnerAdmit = 0
		}},
		{"owner rank above participant admit", func(s *Snapshot) {
			s.Waiters[0].OwnerID = "parent"
			s.Waiters[0].OwnerAdmit = s.Waiters[0].Admit + 1
		}},
		{"owner rank above ledger counter", func(s *Snapshot) {
			s.Waiters[1].Admit = s.AdmitSeq + 1
			s.Waiters[1].OwnerAdmit = s.AdmitSeq + 1
		}},
		{"ownerless waiter rank differs from own admit", func(s *Snapshot) {
			s.Waiters[0].OwnerAdmit++
		}},
		{"live owner rank differs from owner lease", func(s *Snapshot) {
			s.Waiters[0].OwnerID = "parent"
			s.Waiters[0].OwnerAdmit = s.Leases[0].Admit + 1
		}},
		{"stranded promotable waiter", func(s *Snapshot) { s.Waiters[0].MilliCores = 0 }},
		{"used cores above total", func(s *Snapshot) { s.TotalMilliCores = 100; s.HeadroomMilliCores = 100; s.Waiters = nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l, _, _ := busyLedger(t)
			snap := l.Snapshot()
			tc.corrupt(&snap)
			if _, err := Restore(snap, nil); !errors.Is(err, errInvalidSnapshot) {
				t.Fatalf("Restore error = %v, want %v", err, errInvalidSnapshot)
			}
		})
	}
}

func TestRestore_NamesTheRetainedRunWithoutAnOverride(t *testing.T) {
	l, _, _ := busyLedger(t)
	snap := l.Snapshot()
	snap.RetainedRunPriorities = []string{"parent"}
	if _, err := Restore(snap, nil); !errors.Is(err, errInvalidSnapshot) || !strings.Contains(err.Error(), `"parent"`) {
		t.Fatalf("Restore error = %v, want %v naming the run", err, errInvalidSnapshot)
	}
}

func TestRestore_RejectsWaitersOutOfPriorityOrder(t *testing.T) {
	l, _, _ := busyLedger(t)
	snap := l.Snapshot()
	snap.Waiters[0], snap.Waiters[1] = snap.Waiters[1], snap.Waiters[0]
	if _, err := Restore(snap, nil); !errors.Is(err, errInvalidSnapshot) || !strings.Contains(err.Error(), "out of priority order") {
		t.Fatalf("Restore error = %v, want %v naming the waiter order", err, errInvalidSnapshot)
	}
}
