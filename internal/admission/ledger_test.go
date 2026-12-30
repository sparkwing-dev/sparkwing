package admission

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"testing"
)

func testLedger(t *testing.T, cores float64, memory uint64) *Ledger {
	t.Helper()
	l, err := New(Config{TotalCores: cores, TotalMemoryBytes: memory, TokenGen: sequentialTokens()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return l
}

func TestAnUnsetSchedulingPolicyIsAuto(t *testing.T) {
	l, err := New(Config{TotalCores: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got := l.Snapshot().Scheduling; !reflect.DeepEqual(got, AutoPolicy()) {
		t.Fatalf("unset policy schedules as %+v, want auto", got)
	}
	l.SetSchedulingPolicy(SchedulingPolicy{})
	if got := l.Snapshot().Scheduling; !reflect.DeepEqual(got, AutoPolicy()) {
		t.Fatalf("policy changed to unset schedules as %+v, want auto", got)
	}
}

// safety: custom mode with aging_every and priority_aging_after at zero, so equal priorities keep arrival order.
func arrivalOrderPolicy() SchedulingPolicy {
	policy := AutoPolicy()
	policy.AgingEvery, policy.PriorityAgingAfter = 0, 0
	return policy
}

func arrivalOrderLedger(t *testing.T, cores float64) *Ledger {
	t.Helper()
	l, err := New(Config{TotalCores: cores, TokenGen: sequentialTokens(), Scheduling: arrivalOrderPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func sequentialTokens() func() string {
	n := 0
	return func() string {
		n++
		return fmt.Sprintf("token-%d", n)
	}
}

func submit(t *testing.T, l *Ledger, req Request) (Decision, []Event) {
	t.Helper()
	d, events, err := l.Submit(req)
	if err != nil {
		t.Fatalf("Submit(%q): %v", req.ID, err)
	}
	return d, events
}

func mustGrant(t *testing.T, l *Ledger, req Request) Lease {
	t.Helper()
	d, _ := submit(t, l, req)
	if d.Kind != DecisionGranted {
		t.Fatalf("Submit(%q) = %s, want %s", req.ID, d.Kind, DecisionGranted)
	}
	return d.Lease
}

func mustQueue(t *testing.T, l *Ledger, req Request) int {
	t.Helper()
	d, _ := submit(t, l, req)
	if d.Kind != DecisionQueued {
		t.Fatalf("Submit(%q) = %s, want %s", req.ID, d.Kind, DecisionQueued)
	}
	return d.Position
}

func mustRelease(t *testing.T, l *Ledger, id LeaseID) []Event {
	t.Helper()
	events, err := l.Release(id)
	if err != nil {
		t.Fatalf("Release(%s): %v", id, err)
	}
	return events
}

func eventKinds(events []Event) []EventKind {
	kinds := make([]EventKind, len(events))
	for i, ev := range events {
		kinds[i] = ev.Kind
	}
	return kinds
}

func wantKinds(t *testing.T, events []Event, want ...EventKind) {
	t.Helper()
	got := eventKinds(events)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("event kinds = %v, want %v", got, want)
	}
}

func TestSubmit_RejectsInvalidRequests(t *testing.T) {
	cases := []struct {
		name    string
		req     Request
		wantErr error
	}{
		{"empty id", Request{Cores: 1}, ErrInvalidRequest},
		{"negative cores", Request{ID: "r", Cores: -1}, ErrInvalidRequest},
		{"nan cores", Request{ID: "r", Cores: math.NaN()}, ErrInvalidRequest},
		{"inf cores", Request{ID: "r", Cores: math.Inf(1)}, ErrInvalidRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := testLedger(t, 4, 1024)
			before := l.Snapshot()
			d, events, err := l.Submit(tc.req)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Submit = (%+v, %v), want error %v", d, err, tc.wantErr)
			}
			if len(events) != 0 {
				t.Fatalf("rejected submit emitted events %v", events)
			}
			if !reflect.DeepEqual(before, l.Snapshot()) {
				t.Fatal("rejected submit mutated the ledger")
			}
		})
	}
}

func TestSubmit_HostCPUAboveTotalAdmitsClampedAlone(t *testing.T) {
	l := testLedger(t, 4, 1024)
	d, _, err := l.Submit(Request{ID: "r", Cores: 10})
	if err != nil {
		t.Fatalf("Submit = %v, want a clamped grant", err)
	}
	if d.Kind != DecisionGranted {
		t.Fatalf("Submit kind = %v, want granted alone", d.Kind)
	}
	snap := l.Snapshot()
	if len(snap.Leases) != 1 {
		t.Fatalf("leases = %d, want 1", len(snap.Leases))
	}
	le := snap.Leases[0]
	if got := float64(le.MilliCores) / 1000.0; got != 4 {
		t.Fatalf("granted cores = %v, want clamped 4", got)
	}
	if le.MemoryBytes != 0 {
		t.Fatalf("granted memory = %d, want 0", le.MemoryBytes)
	}
}

func TestSubmit_HostMemoryAboveTotalFails(t *testing.T) {
	l := testLedger(t, 4, 1024)
	before := l.Snapshot()
	d, events, err := l.Submit(Request{ID: "r", MemoryBytes: 2048})
	if !errors.Is(err, ErrNeverAdmissible) {
		t.Fatalf("Submit = (%+v, %v), want %v", d, err, ErrNeverAdmissible)
	}
	if len(events) != 0 {
		t.Fatalf("rejected submit emitted events %v", events)
	}
	if !reflect.DeepEqual(before, l.Snapshot()) {
		t.Fatal("rejected submit mutated the ledger")
	}
}

func TestSubmit_StrictHostCPUAboveTotalFails(t *testing.T) {
	l := testLedger(t, 4, 1024)
	before := l.Snapshot()
	d, events, err := l.Submit(Request{ID: "r", Cores: 10, StrictCores: true})
	if !errors.Is(err, ErrNeverAdmissible) {
		t.Fatalf("Submit = (%+v, %v), want %v", d, err, ErrNeverAdmissible)
	}
	if len(events) != 0 {
		t.Fatalf("rejected submit emitted events %v", events)
	}
	if !reflect.DeepEqual(before, l.Snapshot()) {
		t.Fatal("rejected submit mutated the ledger")
	}
}

func TestLivenessFloor_SoleRunAdmitsUnderZeroHeadroom(t *testing.T) {
	l := testLedger(t, 8, 8<<30)
	if _, err := l.SetHeadroom(0, 0); err != nil {
		t.Fatalf("SetHeadroom: %v", err)
	}

	d, _, err := l.Submit(Request{ID: "head", Cores: 4})
	if err != nil {
		t.Fatalf("Submit head: %v", err)
	}
	if d.Kind != DecisionGranted {
		t.Fatalf("head under zero headroom = %s, want granted (liveness floor)", d.Kind)
	}

	mustQueue(t, l, Request{ID: "second", Cores: 4})

	events := mustRelease(t, l, d.Lease.ID)
	if !containsKind(events, EventPromoted) {
		t.Fatalf("releasing the sole run did not promote the waiter: %v", eventKinds(events))
	}
}

func TestSoftHostCPUDeficitAdmitsOneAdditionalMemoryFittingRun(t *testing.T) {
	l := testLedger(t, 8, 16<<30)
	holder := mustGrant(t, l, Request{ID: "holder", Cores: 6, MemoryBytes: 2 << 30})

	d, _, err := l.Submit(Request{ID: "head", Cores: 6, SoftCores: true, MemoryBytes: 2 << 30})
	if err != nil {
		t.Fatalf("Submit head: %v", err)
	}
	if d.Kind != DecisionGranted {
		t.Fatalf("head behind CPU pressure = %s, want granted", d.Kind)
	}

	mustQueue(t, l, Request{ID: "next", Cores: 1, SoftCores: true, MemoryBytes: 2 << 30})

	events := mustRelease(t, l, holder.ID)
	if !containsKind(events, EventPromoted) {
		t.Fatalf("releasing the older holder did not promote the queued run: %v", eventKinds(events))
	}
}

func TestSubmit_UnsatisfiableRefusesWithArithmeticWhileBusyOnlyQueues(t *testing.T) {
	l := testLedger(t, 8, 8<<30)
	mustGrant(t, l, Request{ID: "holder", Cores: 1, MemoryBytes: 6 << 30})

	busy, _, err := l.Submit(Request{ID: "busy", Cores: 1, MemoryBytes: 6 << 30})
	if err != nil {
		t.Fatalf("Submit busy: %v", err)
	}
	if busy.Kind != DecisionQueued {
		t.Fatalf("busy request = %s, want queued: a holder releasing would satisfy it", busy.Kind)
	}

	_, _, err = l.Submit(Request{ID: "huge", MemoryBytes: 12 << 30})
	if !errors.Is(err, ErrNeverAdmissible) {
		t.Fatalf("oversized request err = %v, want %v", err, ErrNeverAdmissible)
	}
	const want = "admission: request can never be admitted: needs 12GiB of memory, this machine has 8GiB"
	if err.Error() != want {
		t.Errorf("refusal = %q, want %q", err.Error(), want)
	}
}

func TestSubmit_UnsatisfiableCoresPinRefusesWithArithmetic(t *testing.T) {
	l := testLedger(t, 8, 8<<30)

	_, _, err := l.Submit(Request{ID: "huge", Cores: 12.5, StrictCores: true})
	if !errors.Is(err, ErrNeverAdmissible) {
		t.Fatalf("oversized pin err = %v, want %v", err, ErrNeverAdmissible)
	}
	const want = "admission: request can never be admitted: needs 12.5 cores, this machine has 8"
	if err.Error() != want {
		t.Errorf("refusal = %q, want %q", err.Error(), want)
	}
}

func TestHostMemoryDeficitStillQueues(t *testing.T) {
	l := testLedger(t, 8, 8<<30)
	mustGrant(t, l, Request{ID: "holder", Cores: 1, MemoryBytes: 6 << 30})

	d, _, err := l.Submit(Request{ID: "head", Cores: 1, MemoryBytes: 6 << 30})
	if err != nil {
		t.Fatalf("Submit head: %v", err)
	}
	if d.Kind != DecisionQueued {
		t.Fatalf("head behind memory pressure = %s, want queued", d.Kind)
	}
}

func TestHostMemoryHeadroomDeficitAdmitsSoleRun(t *testing.T) {
	l := testLedger(t, 8, 8<<30)
	if _, err := l.SetHeadroom(8, 0); err != nil {
		t.Fatalf("SetHeadroom: %v", err)
	}

	d, _, err := l.Submit(Request{ID: "head", MemoryBytes: 1 << 30})
	if err != nil {
		t.Fatalf("Submit head: %v", err)
	}
	if d.Kind != DecisionGranted {
		t.Fatalf("head behind memory headroom = %s, want granted by liveness floor", d.Kind)
	}
}

func containsKind(events []Event, kind EventKind) bool {
	for _, ev := range events {
		if ev.Kind == kind {
			return true
		}
	}
	return false
}

func TestNew_RejectsInvalidConfig(t *testing.T) {
	for _, cores := range []float64{-1, math.NaN(), math.Inf(1)} {
		if _, err := New(Config{TotalCores: cores}); !errors.Is(err, errInvalidConfig) {
			t.Fatalf("New(cores=%v) error = %v, want %v", cores, err, errInvalidConfig)
		}
	}
}

func TestSubmit_GrantsWhenEverythingFits(t *testing.T) {
	l := testLedger(t, 4, 1024)
	d, events, err := l.Submit(Request{
		ID:          "run-1",
		Cores:       2.5,
		MemoryBytes: 512,
	})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if d.Kind != DecisionGranted {
		t.Fatalf("kind = %s, want granted", d.Kind)
	}
	if d.Lease.ID == "" || d.Lease.Token == "" {
		t.Fatalf("granted lease incomplete: %+v", d.Lease)
	}
	wantKinds(t, events, EventGranted)
	if events[0].RequestID != "run-1" || events[0].Lease != d.Lease.ID {
		t.Fatalf("granted event = %+v", events[0])
	}
	snap := l.Snapshot()
	if len(snap.Leases) != 1 || snap.Leases[0].MilliCores != 2500 || snap.Leases[0].MemoryBytes != 512 {
		t.Fatalf("lease state = %+v", snap.Leases)
	}
}

func TestSubmit_ZeroResourceRequestIsGranted(t *testing.T) {
	l := testLedger(t, 0, 0)
	lease := mustGrant(t, l, Request{ID: "anchor"})
	if lease.ID == "" {
		t.Fatal("zero-resource grant has no lease")
	}
}

func TestSubmit_RejectsDuplicateParticipantIDs(t *testing.T) {
	l := testLedger(t, 2, 0)
	mustGrant(t, l, Request{ID: "holder", Cores: 1})
	if _, _, err := l.Submit(Request{ID: "holder", Cores: 1}); !errors.Is(err, ErrDuplicateID) {
		t.Fatalf("resubmit of holder: %v, want %v", err, ErrDuplicateID)
	}
	mustGrant(t, l, Request{ID: "filler", Cores: 1})
	mustQueue(t, l, Request{ID: "waiter", Cores: 1})
	if _, _, err := l.Submit(Request{ID: "waiter", Cores: 1}); !errors.Is(err, ErrDuplicateID) {
		t.Fatalf("resubmit of waiter: %v, want %v", err, ErrDuplicateID)
	}
}

func TestQueue_QueuesAtCapacityAndPromotesInFIFOOrder(t *testing.T) {
	l := testLedger(t, 0, 1)
	leaseA := mustGrant(t, l, Request{ID: "a", MemoryBytes: 1})

	dB, eventsB := submit(t, l, Request{ID: "b", MemoryBytes: 1})
	if dB.Kind != DecisionQueued || dB.Position != 0 {
		t.Fatalf("b = %+v, want queued at position 0", dB)
	}
	wantKinds(t, eventsB, EventQueued)
	if eventsB[0].Position != 0 {
		t.Fatalf("b queued event position = %d, want 0", eventsB[0].Position)
	}

	dC, eventsC := submit(t, l, Request{ID: "c", MemoryBytes: 1})
	if dC.Kind != DecisionQueued || dC.Position != 1 {
		t.Fatalf("c = %+v, want queued at position 1", dC)
	}
	wantKinds(t, eventsC, EventQueued)

	events := mustRelease(t, l, leaseA.ID)
	wantKinds(t, events, EventReleased, EventPromoted)
	if events[1].RequestID != "b" {
		t.Fatalf("promoted %q first, want b", events[1].RequestID)
	}
	leaseB, ok := l.LeaseByID(events[1].Lease)
	if !ok {
		t.Fatalf("promoted lease %s not live", events[1].Lease)
	}

	events = mustRelease(t, l, leaseB.ID)
	wantKinds(t, events, EventReleased, EventPromoted)
	if events[1].RequestID != "c" {
		t.Fatalf("promoted %q, want c", events[1].RequestID)
	}
}

func TestAllOrNothing_WaiterHoldsNothingWhileQueued(t *testing.T) {
	l := testLedger(t, 1, 1024)
	leaseA := mustGrant(t, l, Request{ID: "a", Cores: 1})
	mustQueue(t, l, Request{ID: "b", Cores: 1, MemoryBytes: 512})

	if l.usedMemory != 0 {
		t.Fatalf("queued request holds %d bytes", l.usedMemory)
	}
	if snap := l.Snapshot(); len(snap.Leases) != 1 {
		t.Fatalf("leases = %+v, want only a", snap.Leases)
	}

	events := mustRelease(t, l, leaseA.ID)
	wantKinds(t, events, EventReleased, EventPromoted)
	if snap := l.Snapshot(); len(snap.Leases) != 1 || snap.Leases[0].MilliCores != 1000 || snap.Leases[0].MemoryBytes != 512 {
		t.Fatalf("promotion did not take every resource at once: %+v", snap)
	}
}

func TestWeighted_LightArrivalBackfillsPastHeavyHead(t *testing.T) {
	l := testLedger(t, 0, 4)
	leaseA := mustGrant(t, l, Request{ID: "a", MemoryBytes: 3})
	mustQueue(t, l, Request{ID: "heavy", MemoryBytes: 3})

	d, events := submit(t, l, Request{ID: "light", MemoryBytes: 1})
	if d.Kind != DecisionGranted {
		t.Fatalf("light = %+v, want granted as backfill past the heavy head", d)
	}
	wantKinds(t, events, EventBackfilled, EventGranted)
	if events[0].RequestID != "heavy" || events[0].BypassedBy != "light" || events[0].BackfillCount != 1 {
		t.Fatalf("backfill event = %+v, want heavy bypassed once by light", events[0])
	}
	if snap := l.Snapshot(); len(snap.Waiters) != 1 || snap.Waiters[0].RequestID != "heavy" {
		t.Fatalf("waiters = %+v, want only the heavy head still queued", snap.Waiters)
	}

	events = mustRelease(t, l, leaseA.ID)
	wantKinds(t, events, EventReleased, EventPromoted)
	if events[1].RequestID != "heavy" {
		t.Fatalf("promoted %q, want the heavy head beside the backfill once the older holder ends", events[1].RequestID)
	}
	mustRelease(t, l, d.Lease.ID)
}

func TestFIFO_DisjointResourcesBypassBlockedQueue(t *testing.T) {
	l := testLedger(t, 1, 1)
	mustGrant(t, l, Request{ID: "a", Cores: 1})
	mustQueue(t, l, Request{ID: "b", Cores: 1})
	mustGrant(t, l, Request{ID: "c", MemoryBytes: 1})
}

func TestWeighted_TiesPromoteInArrivalOrder(t *testing.T) {
	l := testLedger(t, 0, 2)
	leaseA := mustGrant(t, l, Request{ID: "a", MemoryBytes: 2})
	mustQueue(t, l, Request{ID: "b", MemoryBytes: 1})
	mustQueue(t, l, Request{ID: "c", MemoryBytes: 1})

	events := mustRelease(t, l, leaseA.ID)
	wantKinds(t, events, EventReleased, EventPromoted, EventPromoted)
	if events[1].RequestID != "b" || events[2].RequestID != "c" {
		t.Fatalf("promotion order = %q, %q; want b then c", events[1].RequestID, events[2].RequestID)
	}
}

func TestRelease_Errors(t *testing.T) {
	l := testLedger(t, 2, 0)
	lease := mustGrant(t, l, Request{ID: "a", Cores: 1})

	if _, err := l.Release("lease-999"); !errors.Is(err, errUnknownLease) {
		t.Fatalf("unknown lease: %v", err)
	}
	mustRelease(t, l, lease.ID)
	if _, err := l.Release(lease.ID); !errors.Is(err, errUnknownLease) {
		t.Fatalf("double release: %v", err)
	}
}

func TestSetHeadroom_ShrinkGatesNewAdmissionWithoutEvicting(t *testing.T) {
	l := testLedger(t, 4, 0)
	mustGrant(t, l, Request{ID: "a", Cores: 2})

	events, err := l.SetHeadroom(2, 0)
	if err != nil || len(events) != 0 {
		t.Fatalf("SetHeadroom = (%v, %v)", events, err)
	}
	if got := len(l.Snapshot().Leases); got != 1 {
		t.Fatalf("headroom shrink evicted: %d leases", got)
	}

	mustQueue(t, l, Request{ID: "b", Cores: 2})

	events, err = l.SetHeadroom(4, 0)
	if err != nil {
		t.Fatalf("SetHeadroom: %v", err)
	}
	wantKinds(t, events, EventPromoted)
	if events[0].RequestID != "b" {
		t.Fatalf("promoted %q, want b", events[0].RequestID)
	}
}

func TestSetHeadroom_ShrinkBelowGrantedNeverEvicts(t *testing.T) {
	l := testLedger(t, 4, 0)
	lease := mustGrant(t, l, Request{ID: "a", Cores: 4})
	if _, err := l.SetHeadroom(1, 0); err != nil {
		t.Fatalf("SetHeadroom: %v", err)
	}
	mustQueue(t, l, Request{ID: "b", Cores: 1})

	events := mustRelease(t, l, lease.ID)
	wantKinds(t, events, EventReleased, EventPromoted)
	if events[1].RequestID != "b" {
		t.Fatalf("promoted %q, want b within the shrunken headroom", events[1].RequestID)
	}
	mustQueue(t, l, Request{ID: "c", Cores: 1})
}

func TestSetHeadroom_EmptyHostAdmitsCPUQueueHead(t *testing.T) {
	l := testLedger(t, 4, 1024)
	if _, err := l.SetHeadroom(0, 0); err != nil {
		t.Fatalf("SetHeadroom: %v", err)
	}

	lease := mustGrant(t, l, Request{ID: "a", Cores: 2})
	mustQueue(t, l, Request{ID: "b", Cores: 2})

	events := mustRelease(t, l, lease.ID)
	wantKinds(t, events, EventReleased, EventPromoted)
	if events[1].RequestID != "b" {
		t.Fatalf("promoted %q, want b", events[1].RequestID)
	}
}

func TestSetHeadroom_AnyResourceHolderSuppressesCPUFloor(t *testing.T) {
	l := testLedger(t, 4, 1024)
	if _, err := l.SetHeadroom(0, 1024); err != nil {
		t.Fatalf("SetHeadroom: %v", err)
	}

	mustGrant(t, l, Request{ID: "holder", MemoryBytes: 1})
	mustQueue(t, l, Request{ID: "waiter", Cores: 1, SoftCores: true})
}

func TestSetHeadroom_MemorySharesEmptyLedgerLivenessFloor(t *testing.T) {
	l := testLedger(t, 4, 1024)
	if _, err := l.SetHeadroom(4, 0); err != nil {
		t.Fatalf("SetHeadroom: %v", err)
	}

	mustGrant(t, l, Request{ID: "head", MemoryBytes: 1})
	mustQueue(t, l, Request{ID: "waiter", MemoryBytes: 1})
}

func TestSetHeadroom_ZeroCostLeaseDoesNotSuppressLivenessFloor(t *testing.T) {
	l := testLedger(t, 4, 1024)
	if _, err := l.SetHeadroom(0, 0); err != nil {
		t.Fatalf("SetHeadroom: %v", err)
	}

	mustGrant(t, l, Request{ID: "connected"})
	mustGrant(t, l, Request{ID: "head", Cores: 1, MemoryBytes: 1})
	mustQueue(t, l, Request{ID: "next", Cores: 1, MemoryBytes: 1})
}

func TestResizeTotals_GatesNewAdmission(t *testing.T) {
	l := testLedger(t, 8, 2048)
	mustGrant(t, l, Request{ID: "holder", Cores: 1, MemoryBytes: 512})
	if _, err := l.ResizeTotals(2, 1024); err != nil {
		t.Fatalf("ResizeTotals: %v", err)
	}

	mustQueue(t, l, Request{ID: "waiter", Cores: 2, MemoryBytes: 1024})
}

func TestResizeTotals_WithdrawnWaitersAreNeverGranted(t *testing.T) {
	l := testLedger(t, 4, 4<<30)
	mustGrant(t, l, Request{ID: "holder", Cores: 2})
	mustQueue(t, l, Request{ID: "gone-a", Cores: 4})
	mustQueue(t, l, Request{ID: "gone-b", Cores: 2})
	mustQueue(t, l, Request{ID: "live", Cores: 2})

	if _, err := l.ResizeTotals(1, 4<<30, "gone-a"); err == nil {
		t.Fatal("resize below the granted cores succeeded")
	}
	if got := len(l.Snapshot().Waiters); got != 3 {
		t.Fatalf("refused resize left %d waiters, want all 3", got)
	}

	// safety: this shrink is below gone-a's demand, so it succeeds only because gone-a leaves in the same step.
	events, err := l.ResizeTotals(3, 4<<30, "gone-a", "gone-b")
	if err != nil {
		t.Fatalf("ResizeTotals: %v", err)
	}
	if containsKind(events, EventPromoted) {
		t.Fatalf("shrink promoted a waiter: %v", eventKinds(events))
	}
	if _, err := l.ResizeTotals(4, 4<<30); err != nil {
		t.Fatalf("ResizeTotals: %v", err)
	}
	if events, err = l.SetHeadroom(4, 4<<30); err != nil {
		t.Fatalf("SetHeadroom: %v", err)
	}
	if len(events) != 1 || events[0].Kind != EventPromoted || events[0].RequestID != "live" {
		t.Fatalf("growth events %+v, want only live promoted", events)
	}
	if waiters := l.Snapshot().Waiters; len(waiters) != 0 {
		t.Fatalf("waiters %+v remain, want none", waiters)
	}
}

func TestCancelWaiter_CancelsSeveralBeforeGrantingAny(t *testing.T) {
	l := testLedger(t, 4, 4<<30)
	mustGrant(t, l, Request{ID: "holder", Cores: 2})
	mustQueue(t, l, Request{ID: "gone-a", Cores: 4})
	mustQueue(t, l, Request{ID: "gone-b", Cores: 2})
	mustQueue(t, l, Request{ID: "live", Cores: 2})

	events := l.CancelWaiter("gone-a", "gone-b")
	if len(events) != 1 || events[0].Kind != EventPromoted || events[0].RequestID != "live" {
		t.Fatalf("cancellation events %+v, want only live promoted", events)
	}
	if waiters := l.Snapshot().Waiters; len(waiters) != 0 {
		t.Fatalf("waiters %+v remain, want none", waiters)
	}
}

func TestLivenessFloor_IdleBoxAdmitsChargeAboveHeadroom(t *testing.T) {
	l := testLedger(t, 4, 8<<30)
	if _, err := l.SetHeadroom(3.199, 8<<30); err != nil {
		t.Fatalf("SetHeadroom: %v", err)
	}

	d, _, err := l.Submit(Request{ID: "deploy", Cores: 3.2})
	if err != nil {
		t.Fatalf("Submit deploy: %v", err)
	}
	if d.Kind != DecisionGranted {
		t.Fatalf("idle-box deploy at 3.2 cores under 3.199 headroom = %s, want granted (liveness floor)", d.Kind)
	}
}

func TestResizeTotals_GrowAdmitsSecondRunAgainstRealBudget(t *testing.T) {
	l := testLedger(t, 4, 4<<30)
	mustGrant(t, l, Request{ID: "holder", Cores: 3})
	mustQueue(t, l, Request{ID: "second", Cores: 3})

	if _, err := l.ResizeTotals(8, 4<<30); err != nil {
		t.Fatalf("ResizeTotals: %v", err)
	}
	events, err := l.SetHeadroom(8, 4<<30)
	if err != nil {
		t.Fatalf("SetHeadroom: %v", err)
	}
	if !containsKind(events, EventPromoted) {
		t.Fatalf("second run not promoted after growing to the real budget: %v", eventKinds(events))
	}
}

func TestResizeTotals_GrowthGrantsWaiterThatNowFitsOnce(t *testing.T) {
	for _, tc := range []struct {
		name     string
		total    float64
		holder   Request
		waiter   Request
		headroom float64
		grow     float64
	}{
		{
			name: "strict waiter", total: 2, holder: Request{ID: "holder", Cores: 1, StrictCores: true},
			waiter: Request{ID: "waiter", Cores: 2, StrictCores: true}, headroom: 3.2, grow: 4,
		},
		{
			name: "strict waiter kept by a refused shrink", total: 4, holder: Request{ID: "holder", Cores: 2, StrictCores: true},
			waiter: Request{ID: "waiter", Cores: 3, StrictCores: true}, headroom: 12.8, grow: 16,
		},
		{
			name: "soft waiter on a full total", total: 2, holder: Request{ID: "holder", Cores: 2, StrictCores: true},
			waiter: Request{ID: "waiter", Cores: 1, SoftCores: true}, headroom: 3.2, grow: 4,
		},
		// safety: the soft rule reads the total, so headroom at the old total
		// still admits once the total grows.
		{
			name: "soft waiter with headroom at the old total", total: 2, holder: Request{ID: "holder", Cores: 2, StrictCores: true},
			waiter: Request{ID: "waiter", Cores: 1, SoftCores: true}, headroom: 2, grow: 4,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := testLedger(t, tc.total, 0)
			mustGrant(t, l, tc.holder)
			if _, err := l.SetHeadroom(tc.headroom, 0); err != nil {
				t.Fatalf("SetHeadroom: %v", err)
			}
			mustQueue(t, l, tc.waiter)

			events, err := l.ResizeTotals(tc.grow, 0)
			if err != nil {
				t.Fatalf("ResizeTotals: %v", err)
			}
			wantKinds(t, events, EventPromoted)
			if events[0].RequestID != tc.waiter.ID {
				t.Fatalf("promoted %q, want %q", events[0].RequestID, tc.waiter.ID)
			}
			snap := l.Snapshot()
			if len(snap.Leases) != 2 || len(snap.Waiters) != 0 {
				t.Fatalf("after growth: %d leases and %d waiters, want 2 and 0", len(snap.Leases), len(snap.Waiters))
			}
			again, err := l.SetHeadroom(tc.headroom, 0)
			if err != nil {
				t.Fatalf("SetHeadroom after growth: %v", err)
			}
			if len(again) != 0 || len(l.Snapshot().Leases) != 2 {
				t.Fatalf("the next sample granted again: %v", eventKinds(again))
			}
		})
	}
}

func TestResizeTotals_GrowthWithoutRoomGrantsNothing(t *testing.T) {
	l := testLedger(t, 2, 0)
	mustGrant(t, l, Request{ID: "holder", Cores: 2, StrictCores: true})
	mustQueue(t, l, Request{ID: "waiter", Cores: 2, StrictCores: true})

	events, err := l.ResizeTotals(4, 0)
	if err != nil {
		t.Fatalf("ResizeTotals: %v", err)
	}
	if len(events) != 0 || len(l.Snapshot().Waiters) != 1 {
		t.Fatalf("waiter granted beyond headroom: %v", eventKinds(events))
	}
}

func TestResizeTotals_RefusedShrinkLeavesLedgerUnchanged(t *testing.T) {
	l := testLedger(t, 4, 0)
	mustGrant(t, l, Request{ID: "holder", Cores: 2, StrictCores: true})
	mustQueue(t, l, Request{ID: "waiter", Cores: 3, StrictCores: true})

	events, err := l.ResizeTotals(2, 0)
	if !errors.Is(err, errInvalidResize) {
		t.Fatalf("shrink below a queued request = %v, want %v", err, errInvalidResize)
	}
	if snap := l.Snapshot(); len(events) != 0 || snap.TotalMilliCores != 4000 || len(snap.Waiters) != 1 {
		t.Fatalf("refused resize changed the ledger: events %v, total %d, waiters %d", eventKinds(events), snap.TotalMilliCores, len(snap.Waiters))
	}
}

func TestResizeTotals_SoftOvercommitSurvivesShrink(t *testing.T) {
	l := testLedger(t, 14, 4<<30)
	a := mustGrant(t, l, Request{ID: "a", Cores: 11.2, SoftCores: true})
	b := mustGrant(t, l, Request{ID: "b", Cores: 11.2, SoftCores: true})

	if _, err := l.ResizeTotals(14, 4<<30); err != nil {
		t.Fatalf("ResizeTotals same totals under soft overcommit: %v", err)
	}
	if _, err := l.ResizeTotals(10, 4<<30); err != nil {
		t.Fatalf("ResizeTotals shrink under soft overcommit: %v", err)
	}
	for _, id := range []LeaseID{a.ID, b.ID} {
		if _, ok := l.LeaseByID(id); !ok {
			t.Fatalf("lease %s lost across resize", id)
		}
	}
}

func TestResizeTotals_HardOvercommitStillRejected(t *testing.T) {
	l := testLedger(t, 4, 2048)
	mustGrant(t, l, Request{ID: "holder", Cores: 3})
	if _, err := l.ResizeTotals(2, 2048); !errors.Is(err, errInvalidResize) {
		t.Fatalf("ResizeTotals under hard overcommit = %v, want %v", err, errInvalidResize)
	}
}

func TestResizeTotals_MemoryOvercommitRejectedEvenWithSoftCores(t *testing.T) {
	l := testLedger(t, 4, 2048)
	mustGrant(t, l, Request{ID: "holder", Cores: 1, MemoryBytes: 512, SoftCores: true})
	if _, err := l.ResizeTotals(4, 256); !errors.Is(err, errInvalidResize) {
		t.Fatalf("ResizeTotals under memory overcommit = %v, want %v", err, errInvalidResize)
	}
}

func TestSetHeadroom_RejectsInvalidValues(t *testing.T) {
	l := testLedger(t, 4, 0)
	for _, cores := range []float64{-1, math.NaN(), math.Inf(1)} {
		if _, err := l.SetHeadroom(cores, 0); !errors.Is(err, errInvalidHeadroom) {
			t.Fatalf("SetHeadroom(%v) error = %v, want %v", cores, err, errInvalidHeadroom)
		}
	}
}

func TestLeaseByID_ReportsLiveness(t *testing.T) {
	l := testLedger(t, 2, 0)
	lease := mustGrant(t, l, Request{ID: "a", Cores: 1})
	got, ok := l.LeaseByID(lease.ID)
	if !ok || got != lease {
		t.Fatalf("LeaseByID = (%+v, %v), want (%+v, true)", got, ok, lease)
	}
	mustRelease(t, l, lease.ID)
	if _, ok := l.LeaseByID(lease.ID); ok {
		t.Fatal("released lease still resolves")
	}
}

func TestNew_DefaultTokenGeneratorMintsUniqueTokens(t *testing.T) {
	l, err := New(Config{TotalCores: 1})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	first := mustGrant(t, l, Request{ID: "a"})
	second := mustGrant(t, l, Request{ID: "b"})
	if len(first.Token) != 32 || len(second.Token) != 32 {
		t.Fatalf("token lengths = %d, %d; want 32 hex chars", len(first.Token), len(second.Token))
	}
	if first.Token == second.Token {
		t.Fatal("default generator repeated a token")
	}
}

func TestGrant_RetriesTokensTheGeneratorRepeats(t *testing.T) {
	tokens := []string{"dup", "dup", "fresh"}
	l, err := New(Config{TotalCores: 1, TokenGen: func() string {
		tok := tokens[0]
		if len(tokens) > 1 {
			tokens = tokens[1:]
		}
		return tok
	}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	mustGrant(t, l, Request{ID: "a"})
	lease := mustGrant(t, l, Request{ID: "b"})
	if lease.Token != "fresh" {
		t.Fatalf("token = %q, want the retried %q", lease.Token, "fresh")
	}
}

func TestInvariants_ViolationPanicsFailFast(t *testing.T) {
	l := testLedger(t, 4, 0)
	mustGrant(t, l, Request{ID: "a", Cores: 1})
	l.usedMilliCores = 999999
	defer func() {
		if recover() == nil {
			t.Fatal("corrupted ledger did not panic")
		}
	}()
	l.mustHoldInvariants()
}

func TestEvents_SequenceIsMonotonicAndContiguous(t *testing.T) {
	l := testLedger(t, 2, 1024)
	var all []Event
	collect := func(events []Event) {
		all = append(all, events...)
	}

	d, events := submit(t, l, Request{ID: "a", Cores: 2})
	collect(events)
	_, events = submit(t, l, Request{ID: "b", Cores: 1})
	collect(events)
	_, events = submit(t, l, Request{ID: "c", MemoryBytes: 512})
	collect(events)
	collect(mustRelease(t, l, d.Lease.ID))

	for i, ev := range all {
		if ev.Seq != uint64(i+1) {
			t.Fatalf("event %d has seq %d, want %d: %+v", i, ev.Seq, i+1, ev)
		}
	}
}
