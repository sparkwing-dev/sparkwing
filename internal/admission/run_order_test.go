package admission

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func burstFinishOrder(t *testing.T, runs, chain int) (finished, served []string) {
	t.Helper()
	l, err := New(Config{TotalCores: 1, TokenGen: sequentialTokens(), Scheduling: AutoPolicy()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for run := range runs {
		mustGrant(t, l, Request{ID: fmt.Sprintf("run-%d", run)})
	}
	next := make([]int, runs)
	running := map[string]LeaseID{}
	owners := map[string]int{}
	ready := func(run int) {
		id := fmt.Sprintf("run-%d/node-%d", run, next[run])
		next[run]++
		owners[id] = run
		d, _ := submit(t, l, Request{ID: id, OwnerID: fmt.Sprintf("run-%d", run), Cores: 1})
		if d.Kind == DecisionGranted {
			running[id] = d.Lease.ID
			served = append(served, id)
		}
	}
	for run := range runs {
		ready(run)
	}
	for len(running) > 0 {
		var id string
		for candidate := range running {
			id = candidate
		}
		lease := running[id]
		delete(running, id)
		events := mustRelease(t, l, lease, id)
		run := owners[id]
		if next[run] == chain {
			finished = append(finished, fmt.Sprintf("run-%d", run))
		}
		for _, event := range events {
			if event.Kind == EventPromoted {
				running[event.RequestID] = event.Lease
				served = append(served, event.RequestID)
			}
		}
		if next[run] < chain {
			ready(run)
		}
	}
	return finished, served
}

func TestABurstOfRunsFinishesInArrivalOrder(t *testing.T) {
	t.Parallel()
	finished, served := burstFinishOrder(t, 3, 3)
	if want := []string{"run-0", "run-1", "run-2"}; !slices.Equal(finished, want) {
		t.Fatalf("runs finished %v, want %v; nodes served %v", finished, want, served)
	}
	if first, last := slices.Index(served, "run-0/node-2"), slices.Index(served, "run-2/node-0"); first > last {
		t.Fatalf("the last run started before the first run finished; nodes served %v", served)
	}
}

func grantsBeforeNewerRunServed(t *testing.T, arrivals int) int {
	t.Helper()
	l, err := New(Config{TotalCores: 1, TokenGen: sequentialTokens(), Scheduling: AutoPolicy()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	mustGrant(t, l, Request{ID: "owner-older"})
	mustGrant(t, l, Request{ID: "owner-newer"})
	holder := mustGrant(t, l, Request{ID: "holder", Cores: 1})
	running, member := holder.ID, "holder"
	mustQueue(t, l, Request{ID: "newer-node", OwnerID: "owner-newer", Cores: 1})
	for i := range arrivals {
		mustQueue(t, l, Request{ID: fmt.Sprintf("older-%02d", i), OwnerID: "owner-older", Cores: 1})
		for _, event := range mustRelease(t, l, running, member) {
			if event.Kind != EventPromoted {
				continue
			}
			if event.RequestID == "newer-node" {
				return i
			}
			running, member = event.Lease, event.RequestID
		}
	}
	t.Fatalf("newer-node waited through %d older arrivals", arrivals)
	return arrivals
}

func TestAnOlderRunsArrivalsPassANewerRunsNodeABoundedNumberOfTimes(t *testing.T) {
	t.Parallel()
	if got, bound := grantsBeforeNewerRunServed(t, 40), int(AutoPolicy().AgingEvery); got >= bound {
		t.Fatalf("an older run's nodes passed a newer run's queued node %d times, want fewer than AgingEvery (%d)", got, bound)
	}
}

func grantsBeforeLowerPriorityServed(t *testing.T, arrivals int) int {
	t.Helper()
	l, err := New(Config{TotalCores: 1, TokenGen: sequentialTokens(), Scheduling: AutoPolicy()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	holder := mustGrant(t, l, Request{ID: "holder", Cores: 1})
	running, member := holder.ID, "holder"
	mustQueue(t, l, Request{ID: "low", Cores: 1, Priority: 9})
	for i := range arrivals {
		mustQueue(t, l, Request{ID: fmt.Sprintf("high-%03d", i), Cores: 1, Priority: 10})
		for _, event := range mustRelease(t, l, running, member) {
			if event.Kind != EventPromoted {
				continue
			}
			if event.RequestID == "low" {
				return i
			}
			running, member = event.Lease, event.RequestID
		}
	}
	t.Fatalf("the priority-9 job waited through %d priority-10 arrivals", arrivals)
	return arrivals
}

func TestALowerPriorityJobIsPassedABoundedNumberOfTimes(t *testing.T) {
	t.Parallel()
	bound := int(AutoPolicy().PriorityAgingAfter)
	if got := grantsBeforeLowerPriorityServed(t, 4*bound+8); got > bound {
		t.Fatalf("higher-priority jobs passed a lower-priority one %d times, want at most PriorityAgingAfter (%d)", got, bound)
	}
}

func TestOverdueFittingWaitersRetainArrivalOrderAcrossClasses(t *testing.T) {
	policy := AutoPolicy()
	policy.PriorityAgingAfter = 2
	l, err := New(Config{TotalCores: 1, TokenGen: sequentialTokens(), Scheduling: policy})
	if err != nil {
		t.Fatal(err)
	}
	holder := mustGrant(t, l, Request{ID: "holder", Cores: 1})
	mustQueue(t, l, Request{ID: "first", Class: classBatch, Priority: 1, Cores: 1})
	for i := range 5 {
		mustQueue(t, l, Request{ID: fmt.Sprintf("later-%d", i), Class: ClassCritical, Priority: 10, Cores: 1})
	}
	mustRelease(t, l, holder.ID, "holder")
	if got := l.Snapshot().Leases[0].RequestID; got != "first" {
		t.Fatalf("first fitting overdue waiter lost its turn to %q", got)
	}
}

func TestPriorityAgingWorksWithoutClassAging(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after uint64
		first string
	}{
		{"threshold reached", 2, "low"},
		{"strict priority", 0, "high"},
		{"threshold beyond current sequence", ^uint64(0), "high"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, err := New(Config{TotalCores: 1, Scheduling: SchedulingPolicy{PriorityAgingAfter: tc.after}})
			if err != nil {
				t.Fatal(err)
			}
			holder := mustGrant(t, l, Request{ID: "holder", Cores: 1})
			mustQueue(t, l, Request{ID: "low", Priority: -1, Cores: 1})
			mustQueue(t, l, Request{ID: "high", Priority: 1, Cores: 1})
			mustGrant(t, l, Request{ID: "unrelated"})
			mustRelease(t, l, holder.ID, "holder")
			for _, lease := range l.Snapshot().Leases {
				if lease.MilliCores > 0 && lease.RequestID == tc.first {
					return
				}
			}
			t.Fatalf("expected the next core grant to go to %q", tc.first)
		})
	}
}

func TestRestoreAcceptsPreviousAutoQueueOrder(t *testing.T) {
	l, err := New(Config{TotalCores: 1, TokenGen: sequentialTokens()})
	if err != nil {
		t.Fatal(err)
	}
	mustGrant(t, l, Request{ID: "earlier-run"})
	mustGrant(t, l, Request{ID: "later-run"})
	mustGrant(t, l, Request{ID: "holder", Cores: 1})
	mustQueue(t, l, Request{ID: "first-ready", OwnerID: "later-run", Cores: 1})
	mustQueue(t, l, Request{ID: "second-ready", OwnerID: "earlier-run", Cores: 1})
	snap := l.Snapshot()
	snap.Scheduling = SchedulingPolicy{
		AgingEvery:  4,
		ClassWeight: map[WorkloadClass]int{classNormal: 4},
	}
	restored, err := Restore(snap, sequentialTokens())
	if err != nil {
		t.Fatalf("restore previous auto queue: %v", err)
	}
	restored.SetSchedulingPolicy(AutoPolicy())
	if next := restored.Snapshot().Waiters[0].RequestID; next != "second-ready" {
		t.Fatalf("upgraded queue favors %q", next)
	}
}

func TestRelativePriorityRespectsOverdueWaiters(t *testing.T) {
	for _, tc := range []struct {
		mode, target string
	}{
		{wingwire.PriorityFront, "later"},
		{wingwire.PriorityBack, "first"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			for _, after := range []uint64{0, 1} {
				policy := AutoPolicy()
				policy.PriorityAgingAfter = after
				l, err := New(Config{TotalCores: 1, TokenGen: sequentialTokens(), Scheduling: policy})
				if err != nil {
					t.Fatal(err)
				}
				holder := mustGrant(t, l, Request{ID: "holder", Cores: 1})
				mustQueue(t, l, Request{ID: "first", Cores: 1})
				mustQueue(t, l, Request{ID: "later", Cores: 1})
				priority := wingwire.ResolveRelativePriority([]wingwire.Waiter{{Priority: 0}}, tc.mode)
				if changed, _ := l.SetPriority(tc.target, priority); changed != 1 {
					t.Fatalf("changed %d priorities, want 1", changed)
				}
				mustRelease(t, l, holder.ID, "holder")
				want := "later"
				if after == 1 {
					want = "first"
				}
				if got := l.Snapshot().Leases[0].RequestID; got != want {
					t.Fatalf("priority aging after %d: granted %q, want %q", after, got, want)
				}
			}
		})
	}
}
