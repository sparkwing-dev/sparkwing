package admission

import (
	"fmt"
	"testing"
	"time"
)

func TestWeighted_PromotionBackfillsPastNonFittingHeavyHead(t *testing.T) {
	l := testLedger(t, 0, 0)
	heavyHolder := mustGrant(t, l, Request{ID: "holder-heavy", Semaphores: []SemaphoreClaim{sem("k", 8, 6, PolicyQueue)}})
	lightHolder := mustGrant(t, l, Request{ID: "holder-light", Semaphores: []SemaphoreClaim{sem("k", 8, 2, PolicyQueue)}})
	mustQueue(t, l, Request{ID: "heavy", Semaphores: []SemaphoreClaim{sem("k", 8, 6, PolicyQueue)}})
	mustQueue(t, l, Request{ID: "light", Semaphores: []SemaphoreClaim{sem("k", 8, 2, PolicyQueue)}})
	_ = heavyHolder

	events := mustRelease(t, l, lightHolder.ID, "holder-light")
	wantKinds(t, events, EventReleased, EventBackfilled, EventPromoted)
	if events[1].RequestID != "heavy" || events[1].BypassedBy != "light" || events[1].BackfillCount != 1 {
		t.Fatalf("backfill event = %+v, want heavy bypassed once by light", events[1])
	}
	if events[2].RequestID != "light" {
		t.Fatalf("promoted %q, want light backfilling behind the non-fitting heavy head", events[2].RequestID)
	}
	if snap := l.Snapshot(); len(snap.Waiters) != 1 || snap.Waiters[0].RequestID != "heavy" {
		t.Fatalf("waiters = %+v, want only heavy still queued", snap.Waiters)
	}
}

func TestWeighted_BackfillThatWouldDelayTheHeadQueues(t *testing.T) {
	l := testLedger(t, 0, 0)
	older := mustGrant(t, l, Request{ID: "older", Semaphores: []SemaphoreClaim{sem("k", 10, 5, PolicyQueue)}})
	mustQueue(t, l, Request{ID: "heavy", Semaphores: []SemaphoreClaim{sem("k", 10, 8, PolicyQueue)}})

	if pos := mustQueue(t, l, Request{ID: "light", Semaphores: []SemaphoreClaim{sem("k", 10, 5, PolicyQueue)}}); pos != 1 {
		t.Fatalf("light position = %d, want behind heavy: running it would hold heavy out once the older holder ends", pos)
	}

	events := mustRelease(t, l, older.ID, "older")
	wantKinds(t, events, EventReleased, EventPromoted)
	if events[1].RequestID != "heavy" {
		t.Fatalf("promoted %q, want heavy the moment the older holder ends", events[1].RequestID)
	}
	if snap := l.Snapshot(); len(snap.Waiters) != 1 || snap.Waiters[0].RequestID != "light" {
		t.Fatalf("waiters = %+v, want light still queued", snap.Waiters)
	}
}

func TestWeighted_HostMemoryBackfillPastHeavyHead(t *testing.T) {
	l := testLedger(t, 0, 8<<30)
	holder := mustGrant(t, l, Request{ID: "holder", MemoryBytes: 6 << 30})
	mustQueue(t, l, Request{ID: "heavy", MemoryBytes: 6 << 30})

	d, _ := submit(t, l, Request{ID: "light", MemoryBytes: 2 << 30})
	if d.Kind != DecisionGranted {
		t.Fatalf("light = %+v, want granted: free memory backfills past the heavy head blocked by the older holder", d)
	}
	if snap := l.Snapshot(); len(snap.Waiters) != 1 || snap.Waiters[0].RequestID != "heavy" {
		t.Fatalf("waiters = %+v, want only heavy queued", snap.Waiters)
	}

	events := mustRelease(t, l, holder.ID, "holder")
	wantKinds(t, events, EventReleased, EventPromoted)
	if events[1].RequestID != "heavy" {
		t.Fatalf("promoted %q, want heavy once the older holder frees its memory", events[1].RequestID)
	}
}

func TestWeighted_SteadyPressureKeepsAStreamBehindTheHead(t *testing.T) {
	l := testLedger(t, 0, 8<<30)
	mustGrant(t, l, Request{ID: "guard", MemoryBytes: 1})
	if _, err := l.SetHeadroom(0, 5<<30); err != nil {
		t.Fatalf("set headroom: %v", err)
	}
	mustQueue(t, l, Request{ID: "heavy", MemoryBytes: 6 << 30})
	for i := range 3 {
		id := fmt.Sprintf("light-%d", i)
		if pos := mustQueue(t, l, Request{ID: id, MemoryBytes: 4 << 30}); pos != i+1 {
			t.Fatalf("%s position = %d, want behind heavy: under steady pressure it would hold heavy out", id, pos)
		}
	}
	l = restoreRoundTrip(t, l)

	events, err := l.SetHeadroom(0, 8<<30)
	if err != nil {
		t.Fatalf("restore headroom: %v", err)
	}
	wantKinds(t, events, EventPromoted)
	if events[0].RequestID != "heavy" {
		t.Fatalf("promoted %q, want heavy first", events[0].RequestID)
	}
}

func TestAutoBackfillAdmitsMeasuredShortWorkWithinDelayBudget(t *testing.T) {
	l, err := New(Config{
		TotalMemoryBytes: 8 << 30,
		Scheduling: SchedulingPolicy{BackfillDelay: map[WorkloadClass]time.Duration{
			classNormal: 2500 * time.Millisecond,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	mustGrant(t, l, Request{ID: "guard", MemoryBytes: 1})
	if _, err := l.SetHeadroom(0, 5<<30); err != nil {
		t.Fatalf("set headroom: %v", err)
	}
	mustQueue(t, l, Request{ID: "four-minute", MemoryBytes: 6 << 30, Class: classNormal})

	for _, id := range []string{"one-second-1", "one-second-2"} {
		lease := mustGrant(t, l, Request{ID: id, MemoryBytes: 4 << 30, ExpectedP99MS: 1000})
		mustRelease(t, l, lease.ID, id)
	}
	if got := l.Snapshot().Waiters[0].BackfillDelayMS; got != 2000 {
		t.Fatalf("backfill delay = %dms, want 2000ms", got)
	}
	if pos := mustQueue(t, l, Request{ID: "one-second-3", MemoryBytes: 4 << 30, ExpectedP99MS: 1000}); pos != 1 {
		t.Fatalf("third short request position = %d, want protected behind the older waiter", pos)
	}
}

func TestAutoBackfillUnknownDurationCannotSpendProtectedDelayBudget(t *testing.T) {
	l, err := New(Config{TotalMemoryBytes: 8 << 30, Scheduling: AutoPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	mustGrant(t, l, Request{ID: "guard", MemoryBytes: 1})
	if _, err := l.SetHeadroom(0, 5<<30); err != nil {
		t.Fatalf("set headroom: %v", err)
	}
	mustQueue(t, l, Request{ID: "older", MemoryBytes: 6 << 30})
	first := mustGrant(t, l, Request{ID: "first", MemoryBytes: 4 << 30, ExpectedP99MS: 500})
	mustRelease(t, l, first.ID, "first")
	if pos := mustQueue(t, l, Request{ID: "unknown", MemoryBytes: 4 << 30}); pos != 1 {
		t.Fatalf("unknown-duration request position = %d, want it behind the protected waiter", pos)
	}
}

func TestWideCPUReservationSurvivesYoungerArrivals(t *testing.T) {
	l, err := New(Config{TotalCores: 10, Scheduling: AutoPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.SetHeadroom(6.693, 0); err != nil {
		t.Fatal(err)
	}
	pinned := func(id string, cores float64) Request {
		return Request{ID: id, Cores: cores, StrictCores: true}
	}
	holder := mustGrant(t, l, pinned("build", 4))
	mustGrant(t, l, pinned("index", 1))
	for _, id := range []string{"first", "second", "third"} {
		mustQueue(t, l, pinned(id, 4))
	}
	mustQueue(t, l, pinned("three", 3))
	for i := range 50 {
		submit(t, l, pinned(fmt.Sprintf("small-%d", i), 1))
	}
	l = restoreRoundTrip(t, l)
	events := mustRelease(t, l, holder.ID, "build")
	for _, e := range events {
		if e.Kind == EventPromoted {
			if e.RequestID != "first" {
				t.Fatalf("promoted %s ahead of the oldest wide job", e.RequestID)
			}
			return
		}
	}
	t.Fatal("releasing four cores did not promote the oldest four-core job")
}

func TestInteractiveBurstAllowsOneBoundedCPUOvercommit(t *testing.T) {
	l, err := New(Config{TotalCores: 10, TotalMemoryBytes: 8 << 30, Scheduling: AutoPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	mustGrant(t, l, Request{ID: "heavy-1", Cores: 5, MemoryBytes: 3 << 30, StrictCores: true})
	mustGrant(t, l, Request{ID: "heavy-2", Cores: 5, MemoryBytes: 3 << 30, StrictCores: true})
	burst := mustGrant(t, l, Request{ID: "interactive", Cores: 1, MemoryBytes: 1 << 30, StrictCores: true, BurstCores: true})
	if pos := mustQueue(t, l, Request{ID: "second-burst", Cores: 0.5, BurstCores: true}); pos < 0 {
		t.Fatalf("second burst position = %d", pos)
	}
	restored := restoreRoundTrip(t, l)
	if got := restored.Snapshot().Leases; len(got) != 3 || !got[2].BurstCores {
		t.Fatalf("restored leases = %+v", got)
	}
	restored.SetSchedulingPolicy(SchedulingPolicy{})
	mustRelease(t, restored, burst.ID, "interactive")
	if got := restored.Snapshot().Waiters; len(got) != 1 || got[0].RequestID != "second-burst" {
		t.Fatalf("waiters after disabling burst = %+v", got)
	}
}

func TestInteractiveBurstDoesNotRelaxMemory(t *testing.T) {
	l, err := New(Config{TotalCores: 10, TotalMemoryBytes: 8 << 30, Scheduling: AutoPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	mustGrant(t, l, Request{ID: "heavy", Cores: 10, MemoryBytes: 8 << 30})
	if pos := mustQueue(t, l, Request{ID: "interactive", Cores: 1, MemoryBytes: 1, BurstCores: true}); pos < 0 {
		t.Fatalf("memory-bound burst position = %d", pos)
	}
}

func TestWeighted_ProtectedWaiterAllowsBackfillInsideReservedCapacity(t *testing.T) {
	l := testLedger(t, 11, 0)
	older := mustGrant(t, l, Request{ID: "older", Cores: 7})
	mustQueue(t, l, Request{ID: "protected", Cores: 7})
	first := mustGrant(t, l, Request{ID: "light-1", Cores: 2})
	mustRelease(t, l, first.ID, "light-1")

	second := mustGrant(t, l, Request{ID: "light-2", Cores: 2})
	events := mustRelease(t, l, older.ID, "older")
	wantKinds(t, events, EventReleased, EventPromoted)
	if events[1].RequestID != "protected" {
		t.Fatalf("promoted %q, want protected while light-2 still holds reserved spare capacity", events[1].RequestID)
	}
	_ = second
}

func TestWeighted_QueuedBackfillPromotesOnlyWithinTheHeadsReservation(t *testing.T) {
	l := testLedger(t, 0, 8<<30)
	guard := mustGrant(t, l, Request{ID: "guard", MemoryBytes: 3 << 30})
	if _, err := l.SetHeadroom(0, 0); err != nil {
		t.Fatalf("clear headroom: %v", err)
	}
	mustQueue(t, l, Request{ID: "heavy", MemoryBytes: 6 << 30})
	mustQueue(t, l, Request{ID: "light", MemoryBytes: 2 << 30})
	mustQueue(t, l, Request{ID: "late", MemoryBytes: 1 << 30})

	events, err := l.SetHeadroom(0, 8<<30)
	if err != nil {
		t.Fatalf("raise headroom: %v", err)
	}
	wantKinds(t, events, EventBackfilled, EventPromoted)
	if events[0].RequestID != "heavy" || events[0].BypassedBy != "light" || events[0].BackfillCount != 1 {
		t.Fatalf("backfill event = %+v, want heavy bypassed once by light", events[0])
	}
	if events[1].RequestID != "light" {
		t.Fatalf("promoted %q, want light, which still leaves heavy room once the guard ends", events[1].RequestID)
	}
	if got := waiterOrder(l); len(got) != 2 || got[1] != "late" {
		t.Fatalf("waiters = %v, want late held: it would overrun heavy's reservation", got)
	}

	events = mustRelease(t, l, guard.ID, "guard")
	wantKinds(t, events, EventReleased, EventPromoted)
	if events[1].RequestID != "heavy" {
		t.Fatalf("promoted %q, want heavy once the guard ends", events[1].RequestID)
	}
}

func TestPriority_PromotesHighPriorityWaiterBeforeLowerPriorityQueue(t *testing.T) {
	l := testLedger(t, 8, 0)
	holder := mustGrant(t, l, Request{ID: "holder", Cores: 8})
	mustQueue(t, l, Request{ID: "push-1", Cores: 1})
	mustQueue(t, l, Request{ID: "push-2", Cores: 1})
	landPos := mustQueue(t, l, Request{ID: "land", Cores: 1, Priority: 100})
	if landPos != 0 {
		t.Fatalf("land position = %d, want 0 ahead despite lower-priority waiters", landPos)
	}

	events := mustRelease(t, l, holder.ID, "holder")
	wantKinds(t, events, EventReleased, EventPromoted, EventPromoted, EventPromoted)
	if events[1].RequestID != "land" {
		t.Fatalf("first promoted %q, want high-priority land", events[1].RequestID)
	}
}

func TestServiceOrderKeepsEqualPriorityDescendantsBehindEarlierWaiters(t *testing.T) {
	l := testLedger(t, 1, 0)
	older := mustGrant(t, l, Request{ID: "owner-older"})
	newer := mustGrant(t, l, Request{ID: "owner-newer"})
	holder := mustGrant(t, l, Request{ID: "holder", Cores: 1})

	if pos := mustQueue(t, l, Request{ID: "newer-child", OwnerID: "owner-newer", Cores: 1}); pos != 0 {
		t.Fatalf("newer child position = %d, want 0", pos)
	}
	if pos := mustQueue(t, l, Request{ID: "older-child", OwnerID: "owner-older", Cores: 1}); pos != 1 {
		t.Fatalf("older child position = %d, want 1 behind the earlier participant", pos)
	}
	if pos := mustQueue(t, l, Request{ID: "older-child-2", OwnerID: "owner-older", Cores: 1}); pos != 2 {
		t.Fatalf("second older child position = %d, want 2 behind earlier participants", pos)
	}

	snap := l.Snapshot()
	if len(snap.Waiters) != 3 || snap.Waiters[0].RequestID != "newer-child" ||
		snap.Waiters[1].RequestID != "older-child" || snap.Waiters[2].RequestID != "older-child-2" {
		t.Fatalf("service-ordered waiters = %+v", snap.Waiters)
	}
	if snap.Waiters[1].OwnerID != "owner-older" || snap.Waiters[1].OwnerAdmit != snap.Leases[0].Admit {
		t.Fatalf("older owner identity/rank not persisted: waiter=%+v leases=%+v", snap.Waiters[1], snap.Leases)
	}

	restored, err := Restore(snap, func() string { return "restored" })
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	events := mustRelease(t, restored, holder.ID, "holder")
	wantKinds(t, events, EventReleased, EventPromoted)
	if events[1].RequestID != "newer-child" {
		t.Fatalf("first promoted after restore = %q, want newer-child", events[1].RequestID)
	}
	var promoted LeaseState
	for _, lease := range restored.Snapshot().Leases {
		if lease.RequestID == "newer-child" {
			promoted = lease
		}
	}
	if promoted.OwnerID != "owner-newer" || promoted.OwnerAdmit != snap.Leases[1].Admit {
		t.Fatalf("promoted lease lost owner identity/rank: %+v", promoted)
	}

	_ = older
	_ = newer
}

func TestServiceOrderSurvivesSustainedArrivalsFromAnOlderOwner(t *testing.T) {
	l := testLedger(t, 1, 0)
	mustGrant(t, l, Request{ID: "owner-older"})
	mustGrant(t, l, Request{ID: "owner-newer"})
	holder := mustGrant(t, l, Request{ID: "holder", Cores: 1})
	mustQueue(t, l, Request{ID: "waiting-first", OwnerID: "owner-newer", Cores: 1})

	for i := range 40 {
		mustQueue(t, l, Request{ID: fmt.Sprintf("later-%02d", i), OwnerID: "owner-older", Cores: 1})
		if got := l.Snapshot().Waiters[0].RequestID; got != "waiting-first" {
			t.Fatalf("arrival %d moved the older participant behind %q", i+1, got)
		}
	}

	events := mustRelease(t, l, holder.ID, "holder")
	wantKinds(t, events, EventReleased, EventPromoted)
	if events[1].RequestID != "waiting-first" {
		t.Fatalf("first service = %q, want waiting-first", events[1].RequestID)
	}
}

func TestServiceOrderRespectsPriorityAndOwnerlessFIFO(t *testing.T) {
	l := testLedger(t, 1, 0)
	mustGrant(t, l, Request{ID: "owner-older"})
	mustGrant(t, l, Request{ID: "owner-newer"})
	holder := mustGrant(t, l, Request{ID: "holder", Cores: 1})
	mustQueue(t, l, Request{ID: "ownerless-first", Cores: 1})
	mustQueue(t, l, Request{ID: "newer-high", OwnerID: "owner-newer", Cores: 1, Priority: 10})
	mustQueue(t, l, Request{ID: "older-low", OwnerID: "owner-older", Cores: 1})
	mustQueue(t, l, Request{ID: "ownerless-second", Cores: 1})

	events := mustRelease(t, l, holder.ID, "holder")
	wantKinds(t, events, EventReleased, EventPromoted)
	if events[1].RequestID != "newer-high" {
		t.Fatalf("first promoted = %q, want higher-priority newer-high", events[1].RequestID)
	}
	snap := l.Snapshot()
	got := []string{snap.Waiters[0].RequestID, snap.Waiters[1].RequestID, snap.Waiters[2].RequestID}
	want := []string{"ownerless-first", "older-low", "ownerless-second"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("remaining order = %v, want %v", got, want)
		}
	}
}

func TestOwnerAdmissionRankSurvivesOwnerReleaseAndRestore(t *testing.T) {
	l := testLedger(t, 1, 0)
	owner := mustGrant(t, l, Request{ID: "owner"})
	holder := mustGrant(t, l, Request{ID: "holder", Cores: 1})
	mustQueue(t, l, Request{ID: "owned-child", OwnerID: "owner", Cores: 1})
	if events := mustRelease(t, l, owner.ID, "owner"); len(events) != 1 || events[0].Kind != EventReleased {
		t.Fatalf("owner release events = %+v", events)
	}

	snap := l.Snapshot()
	if snap.Waiters[0].OwnerAdmit == 0 || snap.Waiters[0].OwnerAdmit >= snap.Waiters[0].Admit {
		t.Fatalf("captured owner rank = %+v", snap.Waiters[0])
	}
	restored, err := Restore(snap, func() string { return "restored-after-owner-release" })
	if err != nil {
		t.Fatalf("restore released owner descendant: %v", err)
	}
	events := mustRelease(t, restored, holder.ID, "holder")
	wantKinds(t, events, EventReleased, EventPromoted)
	if events[1].RequestID != "owned-child" {
		t.Fatalf("promoted %q, want owned-child", events[1].RequestID)
	}
}

func TestCancelWaiterPreservesProtectedHeadAdmission(t *testing.T) {
	l := testLedger(t, 0, 0)
	older := mustGrant(t, l, Request{ID: "older", Semaphores: []SemaphoreClaim{sem("k", 10, 5, PolicyQueue)}})
	mustGrant(t, l, Request{ID: "other-holder", Semaphores: []SemaphoreClaim{sem("j", 1, 1, PolicyQueue)}})
	mustQueue(t, l, Request{ID: "heavy", Semaphores: []SemaphoreClaim{sem("k", 10, 8, PolicyQueue)}})
	mustQueue(t, l, Request{ID: "cancel-me", Semaphores: []SemaphoreClaim{sem("j", 1, 1, PolicyQueue)}})
	mustQueue(t, l, Request{ID: "light", Semaphores: []SemaphoreClaim{sem("k", 10, 5, PolicyQueue)}})

	events := l.CancelWaiter("cancel-me")
	if len(events) != 0 {
		t.Fatalf("cancel-me events = %+v, want no promotion", events)
	}
	events = mustRelease(t, l, older.ID, "older")
	wantKinds(t, events, EventReleased, EventPromoted)
	if events[1].RequestID != "heavy" {
		t.Fatalf("promoted %q, want protected heavy head", events[1].RequestID)
	}
	if snap := l.Snapshot(); len(snap.Waiters) != 1 || snap.Waiters[0].RequestID != "light" {
		t.Fatalf("waiters = %+v, want light still behind heavy", snap.Waiters)
	}
}

func TestWeighted_HeadroomSqueezeJudgesReservationAtCurrentCapacity(t *testing.T) {
	l := testLedger(t, 0, 8<<30)
	holder := mustGrant(t, l, Request{ID: "holder", MemoryBytes: 5 << 30})
	mustQueue(t, l, Request{ID: "heavy", MemoryBytes: 6 << 30})

	backfill, events := submit(t, l, Request{ID: "backfill", MemoryBytes: 1 << 30})
	if backfill.Kind != DecisionGranted {
		t.Fatalf("backfill = %+v, want granted past the non-fitting heavy head", backfill)
	}
	wantKinds(t, events, EventBackfilled, EventGranted)
	if events[0].RequestID != "heavy" || events[0].BypassedBy != "backfill" || events[0].BackfillCount != 1 {
		t.Fatalf("backfill event = %+v, want heavy bypassed once and so protected", events[0])
	}

	if _, err := l.SetHeadroom(0, 4<<30); err != nil {
		t.Fatalf("squeeze headroom: %v", err)
	}
	mustRelease(t, l, holder.ID, "holder")

	if snap := l.Snapshot(); len(snap.Leases) != 1 {
		t.Fatalf("leases = %+v, want the backfill still held so the host is not idle", snap.Leases)
	}
	small, _ := submit(t, l, Request{ID: "small", MemoryBytes: 64 << 20})
	if small.Kind != DecisionQueued {
		t.Fatalf("small = %+v, want queued: under the 4GiB squeeze heavy no longer fits beside the backfill, "+
			"and more work ahead of it would only keep it out longer", small)
	}
}

func TestWeighted_ReservationCountsYoungerHoldersAgainstTheProtectedHead(t *testing.T) {
	l := testLedger(t, 0, 8<<30)
	mustGrant(t, l, Request{ID: "older", MemoryBytes: 4 << 30})
	mustQueue(t, l, Request{ID: "heavy", MemoryBytes: 5 << 30})

	young, events := submit(t, l, Request{ID: "young", MemoryBytes: 2 << 30})
	if young.Kind != DecisionGranted {
		t.Fatalf("young = %+v, want granted past the non-fitting heavy head", young)
	}
	wantKinds(t, events, EventBackfilled, EventGranted)
	if events[0].RequestID != "heavy" || events[0].BypassedBy != "young" || events[0].BackfillCount != 1 {
		t.Fatalf("backfill event = %+v, want heavy bypassed once and so protected", events[0])
	}

	candidate, _ := submit(t, l, Request{ID: "candidate", MemoryBytes: 2 << 30})
	if candidate.Kind != DecisionQueued {
		t.Fatalf("candidate = %+v, want queued: young outlives the older holder, so 2GiB held plus "+
			"heavy's 5GiB plus another 2GiB overruns the 8GiB the host can offer heavy", candidate)
	}
}

func TestQueuedInteractiveJobWinsAfterNormalBurst(t *testing.T) {
	ledger, err := New(Config{TotalCores: 2, Scheduling: AutoPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	mustGrant(t, ledger, Request{ID: "holder", Cores: 2})
	burst := mustGrant(t, ledger, Request{ID: "normal-burst", Cores: 1, Class: classNormal, BurstCores: true})
	mustQueue(t, ledger, Request{ID: "next-normal", Cores: 1, Class: classNormal, BurstCores: true})
	mustQueue(t, ledger, Request{ID: "next-interactive", Cores: 1, Class: ClassInteractive, BurstCores: true})
	events := mustRelease(t, ledger, burst.ID, "normal-burst")
	wantKinds(t, events, EventReleased, EventPromoted)
	if events[1].RequestID != "next-interactive" {
		t.Fatalf("promoted %q, want next-interactive", events[1].RequestID)
	}
}
