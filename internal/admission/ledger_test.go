package admission

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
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

func sequentialTokens() func() string {
	n := 0
	return func() string {
		n++
		return fmt.Sprintf("token-%d", n)
	}
}

func sem(key string, capacity, cost int, policy Policy) SemaphoreClaim {
	return SemaphoreClaim{Key: key, Capacity: capacity, Cost: cost, Policy: policy}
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

func mustRelease(t *testing.T, l *Ledger, id LeaseID, member string) []Event {
	t.Helper()
	events, err := l.Release(id, member)
	if err != nil {
		t.Fatalf("Release(%s, %q): %v", id, member, err)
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
		{"empty semaphore key", Request{ID: "r", Semaphores: []SemaphoreClaim{sem("", 1, 1, PolicyQueue)}}, ErrInvalidRequest},
		{"duplicate semaphore key", Request{ID: "r", Semaphores: []SemaphoreClaim{sem("k", 2, 1, PolicyQueue), sem("k", 2, 1, PolicyQueue)}}, ErrInvalidRequest},
		{"zero capacity", Request{ID: "r", Semaphores: []SemaphoreClaim{sem("k", 0, 0, PolicyQueue)}}, ErrInvalidRequest},
		{"negative cost", Request{ID: "r", Semaphores: []SemaphoreClaim{sem("k", 2, -1, PolicyQueue)}}, ErrInvalidRequest},
		{"unknown policy", Request{ID: "r", Semaphores: []SemaphoreClaim{sem("k", 2, 1, Policy("coalesce"))}}, ErrInvalidRequest},
		{"semaphore cost above capacity", Request{ID: "r", Semaphores: []SemaphoreClaim{sem("k", 3, 5, PolicyQueue)}}, ErrNeverAdmissible},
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

	events := mustRelease(t, l, d.Lease.ID, "head")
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

	events := mustRelease(t, l, holder.ID, "holder")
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
		Semaphores:  []SemaphoreClaim{sem("deploy", 2, 1, PolicyQueue)},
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
	if len(snap.Semaphores) != 1 || len(snap.Semaphores[0].Holds) != 1 {
		t.Fatalf("semaphore state = %+v", snap.Semaphores)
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

func TestQueuePolicy_QueuesAtCapacityAndPromotesInFIFOOrder(t *testing.T) {
	l := testLedger(t, 0, 0)
	leaseA := mustGrant(t, l, Request{ID: "a", Semaphores: []SemaphoreClaim{sem("k", 1, 1, PolicyQueue)}})

	dB, eventsB := submit(t, l, Request{ID: "b", Semaphores: []SemaphoreClaim{sem("k", 1, 1, PolicyQueue)}})
	if dB.Kind != DecisionQueued || dB.Position != 0 {
		t.Fatalf("b = %+v, want queued at position 0", dB)
	}
	wantKinds(t, eventsB, EventQueued)
	if eventsB[0].Position != 0 {
		t.Fatalf("b queued event position = %d, want 0", eventsB[0].Position)
	}

	dC, eventsC := submit(t, l, Request{ID: "c", Semaphores: []SemaphoreClaim{sem("k", 1, 1, PolicyQueue)}})
	if dC.Kind != DecisionQueued || dC.Position != 1 {
		t.Fatalf("c = %+v, want queued at position 1", dC)
	}
	wantKinds(t, eventsC, EventQueued)

	events := mustRelease(t, l, leaseA.ID, "a")
	wantKinds(t, events, EventReleased, EventPromoted)
	if events[1].RequestID != "b" {
		t.Fatalf("promoted %q first, want b", events[1].RequestID)
	}
	leaseB, ok := l.LeaseByID(events[1].Lease)
	if !ok {
		t.Fatalf("promoted lease %s not live", events[1].Lease)
	}

	events = mustRelease(t, l, leaseB.ID, "b")
	wantKinds(t, events, EventReleased, EventPromoted)
	if events[1].RequestID != "c" {
		t.Fatalf("promoted %q, want c", events[1].RequestID)
	}
}

func TestFailPolicy_FailsWhenSemaphoreFull(t *testing.T) {
	l := testLedger(t, 0, 0)
	mustGrant(t, l, Request{ID: "a", Semaphores: []SemaphoreClaim{sem("k", 1, 1, PolicyQueue)}})
	before := l.Snapshot()
	d, events := submit(t, l, Request{ID: "b", Semaphores: []SemaphoreClaim{sem("k", 1, 1, policyFail)}})
	if d.Kind != DecisionFailed || d.Key != "k" {
		t.Fatalf("decision = %+v, want failed on k", d)
	}
	if len(events) != 0 {
		t.Fatalf("failed decision emitted events %v", events)
	}
	if !reflect.DeepEqual(before, l.Snapshot()) {
		t.Fatal("failed decision mutated the ledger")
	}
}

func TestSkipPolicy_SkipsWhenSemaphoreFull(t *testing.T) {
	l := testLedger(t, 0, 0)
	mustGrant(t, l, Request{ID: "a", Semaphores: []SemaphoreClaim{sem("k", 1, 1, PolicyQueue)}})
	d, events := submit(t, l, Request{ID: "b", Semaphores: []SemaphoreClaim{sem("k", 1, 1, policySkip)}})
	if d.Kind != DecisionSkipped || d.Key != "k" {
		t.Fatalf("decision = %+v, want skipped on k", d)
	}
	if len(events) != 0 {
		t.Fatalf("skipped decision emitted events %v", events)
	}
}

func TestFailPolicy_QueuesWhenOnlyHostBlocks(t *testing.T) {
	l := testLedger(t, 2, 0)
	leaseA := mustGrant(t, l, Request{ID: "a", Cores: 2})
	pos := mustQueue(t, l, Request{ID: "b", Cores: 2, Semaphores: []SemaphoreClaim{sem("k", 1, 1, policyFail)}})
	if pos != 0 {
		t.Fatalf("position = %d, want 0", pos)
	}
	events := mustRelease(t, l, leaseA.ID, "a")
	wantKinds(t, events, EventReleased, EventPromoted)
	if events[1].RequestID != "b" {
		t.Fatalf("promoted %q, want b", events[1].RequestID)
	}
}

func TestFailPolicy_BackfillsWhenItCannotDelayTheHead(t *testing.T) {
	l := testLedger(t, 0, 0)
	mustGrant(t, l, Request{ID: "a", Semaphores: []SemaphoreClaim{sem("k", 3, 2, PolicyQueue)}})
	mustQueue(t, l, Request{ID: "b", Semaphores: []SemaphoreClaim{sem("k", 3, 2, PolicyQueue)}})
	d, events := submit(t, l, Request{ID: "c", Semaphores: []SemaphoreClaim{sem("k", 3, 1, policyFail)}})
	if d.Kind != DecisionGranted {
		t.Fatalf("decision = %+v, want granted: b still fits beside c once the older holder ends", d)
	}
	wantKinds(t, events, EventBackfilled, EventGranted)
	if events[0].RequestID != "b" || events[0].BypassedBy != "c" || events[0].BackfillCount != 1 {
		t.Fatalf("backfill event = %+v, want b bypassed once by c", events[0])
	}
}

func TestFailPolicy_FailsWhenBackfillWouldDelayTheHead(t *testing.T) {
	l := testLedger(t, 0, 0)
	mustGrant(t, l, Request{ID: "a", Semaphores: []SemaphoreClaim{sem("k", 2, 1, PolicyQueue)}})
	mustQueue(t, l, Request{ID: "b", Semaphores: []SemaphoreClaim{sem("k", 2, 2, PolicyQueue)}})
	d, _ := submit(t, l, Request{ID: "c", Semaphores: []SemaphoreClaim{sem("k", 2, 1, policyFail)}})
	if d.Kind != DecisionFailed || d.Key != "k" {
		t.Fatalf("decision = %+v, want failed: running c would hold b out after the older holder ends", d)
	}
}

func TestCancelOthers_EvictsOldestFirstUntilFit(t *testing.T) {
	l := testLedger(t, 0, 0)
	leaseA := mustGrant(t, l, Request{ID: "a", Semaphores: []SemaphoreClaim{sem("k", 3, 1, PolicyQueue)}})
	leaseB := mustGrant(t, l, Request{ID: "b", Semaphores: []SemaphoreClaim{sem("k", 3, 1, PolicyQueue)}})
	leaseC := mustGrant(t, l, Request{ID: "c", Semaphores: []SemaphoreClaim{sem("k", 3, 1, PolicyQueue)}})

	d, events := submit(t, l, Request{ID: "d", Semaphores: []SemaphoreClaim{sem("k", 3, 2, PolicyCancelOthers)}})
	if d.Kind != DecisionGranted {
		t.Fatalf("decision = %+v, want granted", d)
	}
	if !reflect.DeepEqual(d.Evicted, []LeaseID{leaseA.ID, leaseB.ID}) {
		t.Fatalf("evicted = %v, want oldest-first [%s %s]", d.Evicted, leaseA.ID, leaseB.ID)
	}
	wantKinds(t, events, EventEvicted, EventEvicted, EventGranted)
	for i, victim := range []struct {
		requestID string
		lease     LeaseID
	}{{"a", leaseA.ID}, {"b", leaseB.ID}} {
		ev := events[i]
		if ev.RequestID != victim.requestID || ev.Lease != victim.lease || ev.Key != "k" || ev.SupersededBy != d.Lease.ID {
			t.Fatalf("eviction event %d = %+v", i, ev)
		}
	}

	snap := l.Snapshot()
	if len(snap.Semaphores) != 1 {
		t.Fatalf("semaphores = %+v", snap.Semaphores)
	}
	superseded := map[LeaseID]bool{}
	for _, h := range snap.Semaphores[0].Holds {
		superseded[h.Lease] = h.Superseded
	}
	want := map[LeaseID]bool{leaseA.ID: true, leaseB.ID: true, leaseC.ID: false, d.Lease.ID: false}
	if !reflect.DeepEqual(superseded, want) {
		t.Fatalf("superseded map = %v, want %v", superseded, want)
	}

	mustQueue(t, l, Request{ID: "e", Semaphores: []SemaphoreClaim{sem("k", 3, 1, PolicyQueue)}})
	events = mustRelease(t, l, leaseA.ID, "a")
	wantKinds(t, events, EventReleased)
	events = mustRelease(t, l, leaseC.ID, "c")
	wantKinds(t, events, EventReleased, EventPromoted)
	if events[1].RequestID != "e" {
		t.Fatalf("promoted %q, want e", events[1].RequestID)
	}
}

func TestCancelOthers_GrantsWithoutEvictionWhenFits(t *testing.T) {
	l := testLedger(t, 0, 0)
	mustGrant(t, l, Request{ID: "a", Semaphores: []SemaphoreClaim{sem("k", 2, 1, PolicyQueue)}})
	d, events := submit(t, l, Request{ID: "b", Semaphores: []SemaphoreClaim{sem("k", 2, 1, PolicyCancelOthers)}})
	if d.Kind != DecisionGranted || len(d.Evicted) != 0 {
		t.Fatalf("decision = %+v, want grant with no evictions", d)
	}
	wantKinds(t, events, EventGranted)
}

func TestCancelOthers_JumpsQueueAheadOfWaiters(t *testing.T) {
	l := testLedger(t, 0, 0)
	leaseA := mustGrant(t, l, Request{ID: "a", Semaphores: []SemaphoreClaim{sem("k", 1, 1, PolicyQueue)}})
	mustQueue(t, l, Request{ID: "b", Semaphores: []SemaphoreClaim{sem("k", 1, 1, PolicyQueue)}})

	d, events := submit(t, l, Request{ID: "c", Semaphores: []SemaphoreClaim{sem("k", 1, 1, PolicyCancelOthers)}})
	if d.Kind != DecisionGranted {
		t.Fatalf("decision = %+v, want granted past the queue", d)
	}
	if !reflect.DeepEqual(d.Evicted, []LeaseID{leaseA.ID}) {
		t.Fatalf("evicted = %v, want [%s]", d.Evicted, leaseA.ID)
	}
	wantKinds(t, events, EventEvicted, EventGranted)

	if got := len(l.Snapshot().Waiters); got != 1 {
		t.Fatalf("waiters = %d, want b still queued", got)
	}
	events = mustRelease(t, l, d.Lease.ID, "c")
	wantKinds(t, events, EventReleased, EventPromoted)
	if events[1].RequestID != "b" {
		t.Fatalf("promoted %q, want b", events[1].RequestID)
	}
}

func TestCancelOthers_DefersEvictionUntilFullGrant(t *testing.T) {
	l := testLedger(t, 2, 0)
	leaseX := mustGrant(t, l, Request{ID: "x", Cores: 2})
	leaseA := mustGrant(t, l, Request{ID: "a", Semaphores: []SemaphoreClaim{sem("k", 1, 1, PolicyQueue)}})

	pos := mustQueue(t, l, Request{ID: "r", Cores: 2, Semaphores: []SemaphoreClaim{sem("k", 1, 1, PolicyCancelOthers)}})
	if pos != 0 {
		t.Fatalf("position = %d, want 0", pos)
	}
	for _, h := range l.Snapshot().Semaphores[0].Holds {
		if h.Superseded {
			t.Fatal("victim superseded while the superseder is still queued on host cores")
		}
	}

	events := mustRelease(t, l, leaseX.ID, "x")
	wantKinds(t, events, EventReleased, EventEvicted, EventPromoted)
	if events[1].Lease != leaseA.ID || events[1].SupersededBy != events[2].Lease {
		t.Fatalf("eviction event = %+v, promotion event = %+v", events[1], events[2])
	}
	if events[2].RequestID != "r" {
		t.Fatalf("promoted %q, want r", events[2].RequestID)
	}
}

func TestAllOrNothing_WaiterHoldsNothingWhileQueued(t *testing.T) {
	l := testLedger(t, 1, 0)
	leaseA := mustGrant(t, l, Request{ID: "a", Cores: 1})
	mustQueue(t, l, Request{ID: "b", Cores: 1, Semaphores: []SemaphoreClaim{sem("k", 1, 1, PolicyQueue)}})

	snap := l.Snapshot()
	if len(snap.Semaphores) != 0 {
		t.Fatalf("queued request holds semaphores: %+v", snap.Semaphores)
	}
	if len(snap.Leases) != 1 {
		t.Fatalf("leases = %+v, want only a", snap.Leases)
	}

	events := mustRelease(t, l, leaseA.ID, "a")
	wantKinds(t, events, EventReleased, EventPromoted)
	snap = l.Snapshot()
	if len(snap.Semaphores) != 1 || len(snap.Leases) != 1 {
		t.Fatalf("promotion did not take every resource at once: %+v", snap)
	}
}

func TestWeighted_LightArrivalBackfillsPastHeavyHead(t *testing.T) {
	l := testLedger(t, 0, 0)
	leaseA := mustGrant(t, l, Request{ID: "a", Semaphores: []SemaphoreClaim{sem("k", 4, 3, PolicyQueue)}})
	mustQueue(t, l, Request{ID: "heavy", Semaphores: []SemaphoreClaim{sem("k", 4, 3, PolicyQueue)}})

	d, events := submit(t, l, Request{ID: "light", Semaphores: []SemaphoreClaim{sem("k", 4, 1, PolicyQueue)}})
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

	events = mustRelease(t, l, leaseA.ID, "a")
	wantKinds(t, events, EventReleased, EventPromoted)
	if events[1].RequestID != "heavy" {
		t.Fatalf("promoted %q, want the heavy head beside the backfill once the older holder ends", events[1].RequestID)
	}
	mustRelease(t, l, d.Lease.ID, "light")
}

func TestFIFO_DisjointResourcesBypassBlockedQueue(t *testing.T) {
	l := testLedger(t, 0, 0)
	mustGrant(t, l, Request{ID: "a", Semaphores: []SemaphoreClaim{sem("k", 1, 1, PolicyQueue)}})
	mustQueue(t, l, Request{ID: "b", Semaphores: []SemaphoreClaim{sem("k", 1, 1, PolicyQueue)}})
	mustGrant(t, l, Request{ID: "c", Semaphores: []SemaphoreClaim{sem("j", 1, 1, PolicyQueue)}})
}

func TestWeighted_ZeroCostClaimBackfillsPastBlockedWaiter(t *testing.T) {
	l := testLedger(t, 0, 0)
	mustGrant(t, l, Request{ID: "a", Semaphores: []SemaphoreClaim{sem("k", 1, 1, PolicyQueue)}})
	mustQueue(t, l, Request{ID: "b", Semaphores: []SemaphoreClaim{sem("k", 1, 1, PolicyQueue)}})
	d, events := submit(t, l, Request{ID: "c", Semaphores: []SemaphoreClaim{sem("k", 1, 0, PolicyQueue)}})
	if d.Kind != DecisionGranted {
		t.Fatalf("zero-cost c = %+v, want granted: it draws no budget and never delays b", d)
	}
	wantKinds(t, events, EventGranted)
	if snap := l.Snapshot(); len(snap.Waiters) != 1 || snap.Waiters[0].RequestID != "b" {
		t.Fatalf("waiters = %+v, want only b queued", snap.Waiters)
	}
}

func TestFIFO_ZeroCostClaimGrantsAtCapacityWithEmptyQueue(t *testing.T) {
	l := testLedger(t, 0, 0)
	mustGrant(t, l, Request{ID: "a", Semaphores: []SemaphoreClaim{sem("k", 1, 1, PolicyQueue)}})
	mustGrant(t, l, Request{ID: "b", Semaphores: []SemaphoreClaim{sem("k", 1, 0, PolicyQueue)}})
}

func TestWeighted_CapacitySkewMostRestrictiveWins(t *testing.T) {
	l := testLedger(t, 0, 0)
	leaseA := mustGrant(t, l, Request{ID: "a", Semaphores: []SemaphoreClaim{sem("k", 2, 1, PolicyQueue)}})
	mustQueue(t, l, Request{ID: "b", Semaphores: []SemaphoreClaim{sem("k", 5, 3, PolicyQueue)}})

	events := mustRelease(t, l, leaseA.ID, "a")
	wantKinds(t, events, EventReleased, EventPromoted)
	if events[1].RequestID != "b" {
		t.Fatalf("promoted %q, want b once the tighter declaration drained", events[1].RequestID)
	}
}

func TestWeighted_TiesPromoteInArrivalOrder(t *testing.T) {
	l := testLedger(t, 0, 0)
	leaseA := mustGrant(t, l, Request{ID: "a", Semaphores: []SemaphoreClaim{sem("k", 2, 2, PolicyQueue)}})
	mustQueue(t, l, Request{ID: "b", Semaphores: []SemaphoreClaim{sem("k", 2, 1, PolicyQueue)}})
	mustQueue(t, l, Request{ID: "c", Semaphores: []SemaphoreClaim{sem("k", 2, 1, PolicyQueue)}})

	events := mustRelease(t, l, leaseA.ID, "a")
	wantKinds(t, events, EventReleased, EventPromoted, EventPromoted)
	if events[1].RequestID != "b" || events[2].RequestID != "c" {
		t.Fatalf("promotion order = %q, %q; want b then c", events[1].RequestID, events[2].RequestID)
	}
}

func TestAttach_MemberKeepsLeaseAliveAfterOwnerReleases(t *testing.T) {
	l := testLedger(t, 2, 0)
	lease := mustGrant(t, l, Request{ID: "parent", Cores: 2})
	if err := l.Attach(lease.ID, "child", "parent"); err != nil {
		t.Fatalf("Attach: %v", err)
	}
	mustQueue(t, l, Request{ID: "other", Cores: 2})

	events := mustRelease(t, l, lease.ID, "parent")
	if len(events) != 0 {
		t.Fatalf("owner release emitted %v while a member is attached", events)
	}
	if _, ok := l.LeaseByID(lease.ID); !ok {
		t.Fatal("lease died while a member was attached")
	}

	events = mustRelease(t, l, lease.ID, "child")
	wantKinds(t, events, EventReleased, EventPromoted)
	if events[1].RequestID != "other" {
		t.Fatalf("promoted %q, want other", events[1].RequestID)
	}
}

func TestAttach_DrawsNoBudget(t *testing.T) {
	l := testLedger(t, 1, 0)
	lease := mustGrant(t, l, Request{ID: "parent", Cores: 1, Semaphores: []SemaphoreClaim{sem("k", 1, 1, PolicyQueue)}})
	before := l.Snapshot()
	if err := l.Attach(lease.ID, "child", "parent"); err != nil {
		t.Fatalf("Attach at full capacity: %v", err)
	}
	after := l.Snapshot()
	before.Leases[0].Members = nil
	after.Leases[0].Members = nil
	before.Leases[0].Parents = nil
	after.Leases[0].Parents = nil
	if !reflect.DeepEqual(before, after) {
		t.Fatal("attach changed ledger state beyond membership")
	}
}

func TestAttach_Errors(t *testing.T) {
	l := testLedger(t, 2, 0)
	lease := mustGrant(t, l, Request{ID: "parent", Cores: 1})
	mustGrant(t, l, Request{ID: "filler", Cores: 1})
	mustQueue(t, l, Request{ID: "waiting", Cores: 1})

	if err := l.Attach("lease-999", "child", "parent"); !errors.Is(err, errUnknownLease) {
		t.Fatalf("unknown lease: %v", err)
	}
	if err := l.Attach(lease.ID, "", "parent"); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("empty member: %v", err)
	}
	if err := l.Attach(lease.ID, "parent", "parent"); !errors.Is(err, ErrDuplicateID) {
		t.Fatalf("owner re-attach: %v", err)
	}
	if err := l.Attach(lease.ID, "waiting", "parent"); !errors.Is(err, ErrDuplicateID) {
		t.Fatalf("waiter attach: %v", err)
	}
	if err := l.Attach(lease.ID, "child", "filler"); !errors.Is(err, errUnknownMember) {
		t.Fatalf("parent on another lease: %v", err)
	}
}

func TestRelease_Errors(t *testing.T) {
	l := testLedger(t, 2, 0)
	lease := mustGrant(t, l, Request{ID: "a", Cores: 1})

	if _, err := l.Release("lease-999", "a"); !errors.Is(err, errUnknownLease) {
		t.Fatalf("unknown lease: %v", err)
	}
	if _, err := l.Release(lease.ID, "nobody"); !errors.Is(err, errUnknownMember) {
		t.Fatalf("unknown member: %v", err)
	}
	mustRelease(t, l, lease.ID, "a")
	if _, err := l.Release(lease.ID, "a"); !errors.Is(err, errUnknownLease) {
		t.Fatalf("double release: %v", err)
	}
}

func TestReattach_ResolvesLiveTokensOnly(t *testing.T) {
	l := testLedger(t, 2, 0)
	lease := mustGrant(t, l, Request{ID: "a", Cores: 1})

	id, err := l.Reattach(lease.Token)
	if err != nil || id != lease.ID {
		t.Fatalf("Reattach = (%s, %v), want (%s, nil)", id, err, lease.ID)
	}
	if _, err := l.Reattach("bogus"); !errors.Is(err, errUnknownToken) {
		t.Fatalf("bogus token: %v", err)
	}
	mustRelease(t, l, lease.ID, "a")
	if _, err := l.Reattach(lease.Token); !errors.Is(err, errUnknownToken) {
		t.Fatalf("released token: %v", err)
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

	events := mustRelease(t, l, lease.ID, "a")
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

	events := mustRelease(t, l, lease.ID, "a")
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

func TestSetHeadroom_PositiveSemaphoreHolderSuppressesLivenessFloor(t *testing.T) {
	l := testLedger(t, 4, 1024)
	if _, err := l.SetHeadroom(0, 0); err != nil {
		t.Fatalf("SetHeadroom: %v", err)
	}

	mustGrant(t, l, Request{ID: "connected"})
	mustGrant(t, l, Request{
		ID:         "semaphore-holder",
		Semaphores: []SemaphoreClaim{sem("deploy", 1, 1, PolicyQueue)},
	})
	mustQueue(t, l, Request{ID: "host-waiter", Cores: 1, MemoryBytes: 1})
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
	mustRelease(t, l, lease.ID, "a")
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
	l := testLedger(t, 2, 0)
	var all []Event
	collect := func(events []Event) {
		all = append(all, events...)
	}

	d, events := submit(t, l, Request{ID: "a", Cores: 2, Semaphores: []SemaphoreClaim{sem("k", 1, 1, PolicyQueue)}})
	collect(events)
	_, events = submit(t, l, Request{ID: "b", Cores: 1})
	collect(events)
	_, events = submit(t, l, Request{ID: "c", Semaphores: []SemaphoreClaim{sem("k", 1, 1, PolicyCancelOthers)}})
	collect(events)
	collect(mustRelease(t, l, d.Lease.ID, "a"))

	for i, ev := range all {
		if ev.Seq != uint64(i+1) {
			t.Fatalf("event %d has seq %d, want %d: %+v", i, ev.Seq, i+1, ev)
		}
	}
}

func TestAMemoryRequestTheHostCannotOfferDrainsTheMachine(t *testing.T) {
	for _, scheduling := range []SchedulingPolicy{{}, AutoPolicy()} {
		l := testLedger(t, 8, 16<<30)
		l.SetSchedulingPolicy(scheduling)
		if _, err := l.SetHeadroom(6, 4<<30); err != nil {
			t.Fatal(err)
		}
		running := mustGrant(t, l, Request{ID: "running", Cores: 1})
		mustQueue(t, l, Request{ID: "big", Cores: 1, MemoryBytes: 8 << 30})
		mustQueue(t, l, Request{ID: "later", Cores: 1})
		mustRelease(t, l, running.ID, "running")
		if !slices.ContainsFunc(l.Snapshot().Leases, func(ls LeaseState) bool { return ls.RequestID == "big" }) {
			t.Fatal("big is still waiting on a drained machine")
		}
	}
}

func TestAMemoryRequestWaitingForAReservationLeavesOtherJobsRunning(t *testing.T) {
	l := testLedger(t, 8, 16<<30)
	if _, err := l.SetHeadroom(6, 4<<30); err != nil {
		t.Fatal(err)
	}
	mustGrant(t, l, Request{ID: "holder", Cores: 1, MemoryBytes: 2 << 30})
	mustQueue(t, l, Request{ID: "waiting", Cores: 1, MemoryBytes: 4 << 30})
	mustGrant(t, l, Request{ID: "plain", Cores: 1})
}
