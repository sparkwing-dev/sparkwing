package admission

import (
	"fmt"
	"slices"
	"testing"
)

// burstFinishOrder runs a burst of equal-priority runs, each a chain of one-core nodes where a node becomes ready
// when the one before it finishes, through a one-core auto-policy ledger, and returns the runs in the order their last
// node finished and the service order of every node.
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

// grantsBeforeNewerRunServed queues one node of a newer run, then arrivals of an older run's nodes, one per grant, on
// a one-core auto-policy ledger, and returns how many older nodes were served before the newer run's node.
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

// grantsBeforeLowerPriorityServed queues one priority-9 job, then one priority-10 arrival per grant, on a one-core
// auto-policy ledger, and returns how many priority-10 jobs were served before it.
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
