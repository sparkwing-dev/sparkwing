package admission

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/critpath"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func nodeOf(run, node string) string { return string(wingwire.NodeHostParticipant(run, node)) }

func grantOrder(t *testing.T, l *Ledger, hog Lease, hogID string) []string {
	t.Helper()
	var order []string
	events := mustRelease(t, l, hog.ID, hogID)
	for len(events) != 0 {
		var next []Event
		for _, event := range events {
			if event.Kind == EventPromoted {
				order = append(order, event.RequestID)
				next = append(next, mustRelease(t, l, event.Lease, event.RequestID)...)
			}
		}
		events = next
	}
	return order
}

func TestRankOrdersARunsOwnWaiters(t *testing.T) {
	l := testLedger(t, 1, 0)
	hog := mustGrant(t, l, Request{ID: "hog", Cores: 1})
	mustQueue(t, l, Request{ID: nodeOf("run", "lint"), RunArrival: 1, Cores: 1, Rank: 2})
	mustQueue(t, l, Request{ID: nodeOf("run", "vet"), RunArrival: 1, Cores: 1, Rank: 2})
	if position := mustQueue(t, l, Request{ID: nodeOf("run", "compile"), RunArrival: 1, Cores: 1, Rank: 9}); position != 0 {
		t.Fatalf("highest-ranked waiter queued at position %d, want the head", position)
	}
	want := []string{nodeOf("run", "compile"), nodeOf("run", "lint"), nodeOf("run", "vet")}
	if got := grantOrder(t, l, hog, "hog"); !slices.Equal(got, want) {
		t.Fatalf("grant order = %v, want %v", got, want)
	}
}

func TestRankNeverMovesAWaiterPastAnotherRun(t *testing.T) {
	l := arrivalOrderLedger(t, 1)
	hog := mustGrant(t, l, Request{ID: "hog", Cores: 1})
	mustQueue(t, l, Request{ID: nodeOf("first", "a"), Cores: 1, Rank: 1})
	mustQueue(t, l, Request{ID: nodeOf("second", "x"), Cores: 1, Rank: 1})
	mustQueue(t, l, Request{ID: nodeOf("first", "b"), Cores: 1, Rank: 1})
	mustQueue(t, l, Request{ID: nodeOf("second", "urgent"), Cores: 1, Rank: 1000})
	mustQueue(t, l, Request{ID: "unranked", Cores: 1})
	want := []string{nodeOf("first", "a"), nodeOf("second", "urgent"), nodeOf("first", "b"), nodeOf("second", "x"), "unranked"}
	if got := grantOrder(t, l, hog, "hog"); !slices.Equal(got, want) {
		t.Fatalf("grant order = %v, want %v", got, want)
	}
}

func TestRankDoesNotCrossPriorityOrClass(t *testing.T) {
	cases := []struct {
		name          string
		first, second Request
		want          []string
	}{
		{
			name:   "priority",
			first:  Request{ID: nodeOf("run", "low"), RunArrival: 1, Cores: 1, Rank: 1},
			second: Request{ID: nodeOf("run", "high"), RunArrival: 1, Cores: 1, Rank: 9, Priority: 5},
			want:   []string{nodeOf("run", "high"), nodeOf("run", "low"), nodeOf("other", "x")},
		},
		{
			name:   "class",
			first:  Request{ID: nodeOf("run", "normal"), RunArrival: 1, Cores: 1, Rank: 1, Class: classNormal},
			second: Request{ID: nodeOf("run", "batch"), RunArrival: 1, Cores: 1, Rank: 9, Class: classBatch},
			want:   []string{nodeOf("run", "normal"), nodeOf("other", "x"), nodeOf("run", "batch")},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := testLedger(t, 1, 0)
			hog := mustGrant(t, l, Request{ID: "hog", Cores: 1})
			mustQueue(t, l, tc.first)
			mustQueue(t, l, Request{ID: nodeOf("other", "x"), RunArrival: 2, Cores: 1})
			mustQueue(t, l, tc.second)
			if got := grantOrder(t, l, hog, "hog"); !slices.Equal(got, tc.want) {
				t.Fatalf("grant order = %v, want %v: the first waiter must keep its position ahead of the other run", got, tc.want)
			}
		})
	}
}

func TestRankedWaiterThatReachesTheHeadAndFitsStarts(t *testing.T) {
	l := testLedger(t, 4, 0)
	mustGrant(t, l, Request{ID: "hog", Cores: 3})
	mustQueue(t, l, Request{ID: nodeOf("run", "wide"), RunArrival: 1, Cores: 4, Rank: 1})
	decision, events := submit(t, l, Request{ID: nodeOf("run", "narrow"), RunArrival: 1, Cores: 1, Rank: 5})
	if decision.Kind != DecisionGranted {
		t.Fatalf("Submit = %s with events %v, want the one-core job granted: it took the head position and fits", decision.Kind, events)
	}
}

func TestRankKeepsOtherRunsPositionsWhenSizesDiffer(t *testing.T) {
	l := arrivalOrderLedger(t, 2)
	mustGrant(t, l, Request{ID: "hog", Cores: 2})
	mustQueue(t, l, Request{ID: nodeOf("run", "small"), Cores: 1, Rank: 1})
	if position := mustQueue(t, l, Request{ID: nodeOf("other", "x"), Cores: 1}); position != 1 {
		t.Fatalf("other run queued at position %d, want 1", position)
	}
	mustQueue(t, l, Request{ID: nodeOf("run", "wide"), Cores: 2, Rank: 9})
	var order []string
	for _, w := range l.Snapshot().Waiters {
		order = append(order, w.RequestID)
	}
	want := []string{nodeOf("run", "wide"), nodeOf("other", "x"), nodeOf("run", "small")}
	if !slices.Equal(order, want) {
		t.Fatalf("queue = %v, want %v: the other run keeps position 1 behind a different request of the ranked run", order, want)
	}
}

func TestRankedWaiterStopsYielding(t *testing.T) {
	l := testLedger(t, 1, 0)
	hog := mustGrant(t, l, Request{ID: "hog", Cores: 1})
	mustQueue(t, l, Request{ID: nodeOf("run", "leaf"), RunArrival: 1, Cores: 1, Rank: 1})
	for i := range critpath.MaxBypass + 5 {
		mustQueue(t, l, Request{ID: nodeOf("run", fmt.Sprintf("step-%03d", i)), RunArrival: 1, Cores: 1, Rank: 100})
	}
	order := grantOrder(t, l, hog, "hog")
	if position := slices.Index(order, nodeOf("run", "leaf")); position != critpath.MaxBypass {
		t.Fatalf("leaf was admitted at position %d, want exactly %d waiters ahead of it", position, critpath.MaxBypass)
	}
}

func TestRankSurvivesSnapshotRestore(t *testing.T) {
	l := testLedger(t, 1, 0)
	mustGrant(t, l, Request{ID: "hog", Cores: 1})
	mustQueue(t, l, Request{ID: nodeOf("run", "lint"), RunArrival: 1, Cores: 1, Rank: 2})
	mustQueue(t, l, Request{ID: nodeOf("run", "compile"), RunArrival: 1, Cores: 1, Rank: 9})
	restored, err := Restore(l.Snapshot(), sequentialTokens())
	if err != nil {
		t.Fatal(err)
	}
	waiters := restored.Snapshot().Waiters
	if len(waiters) != 2 || waiters[0].RequestID != nodeOf("run", "compile") || waiters[0].Rank != 9 || waiters[1].RankYielded != 1 {
		t.Fatalf("restored waiters = %+v", waiters)
	}
	mustQueue(t, restored, Request{ID: nodeOf("run", "link"), RunArrival: 1, Cores: 1, Rank: 5})
	if got := restored.Snapshot().Waiters[1].RequestID; got != nodeOf("run", "link") {
		t.Fatalf("second waiter after restore = %s", got)
	}
}

func TestRankPreservesEveryOtherRunsTurn(t *testing.T) {
	policies := map[string]SchedulingPolicy{"arrival order": arrivalOrderPolicy(), "auto": AutoPolicy()}
	for name, policy := range policies {
		for seed := range uint64(50) {
			var sequences [2][]string
			for pass, ranked := range []bool{false, true} {
				rng := rand.New(rand.NewPCG(seed, 7))
				l, err := New(Config{TotalCores: 2, TokenGen: sequentialTokens(), Scheduling: policy})
				if err != nil {
					t.Fatal(err)
				}
				hog := mustGrant(t, l, Request{ID: "hog", Cores: 2})
				for i := range 30 + rng.IntN(120) {
					run := fmt.Sprintf("run-%d", rng.IntN(4))
					request := Request{ID: nodeOf(run, fmt.Sprintf("job-%03d", i)), Cores: 1, RunArrival: uint64(run[4]-'0') + 1}
					if rank := int64(1 + rng.IntN(50)); ranked {
						request.Rank = rank
					}
					mustQueue(t, l, request)
				}
				for _, id := range grantOrder(t, l, hog, "hog") {
					sequences[pass] = append(sequences[pass], string(wingwire.HolderRef(id).RunID()))
				}
			}
			if !slices.Equal(sequences[0], sequences[1]) {
				t.Fatalf("%s seed %d: ranks changed the order in which runs were admitted\nunranked %v\nranked   %v", name, seed, sequences[0], sequences[1])
			}
		}
	}
}

func TestRankedArrivalPromotesAnOlderWaiterItBroughtToTheHead(t *testing.T) {
	l := testLedger(t, 4, 0)
	mustGrant(t, l, Request{ID: "hog", Cores: 2})
	mustQueue(t, l, Request{ID: nodeOf("run", "wide"), RunArrival: 1, Cores: 4, Rank: 1})
	mustQueue(t, l, Request{ID: nodeOf("run", "chain"), RunArrival: 1, Cores: 2, Rank: 9, Priority: -1})
	l.SetPriority(nodeOf("run", "chain"), 0)
	_, events := submit(t, l, Request{ID: nodeOf("run", "late"), RunArrival: 1, Cores: 1, Rank: 1})
	promoted := false
	for _, event := range events {
		promoted = promoted || event.Kind == EventPromoted && event.RequestID == nodeOf("run", "chain")
	}
	if !promoted {
		t.Fatalf("events = %+v, want the rank-9 job promoted: the arrival reordered it to the head and it fits", events)
	}
}

func TestRankDoesNotTakeAnOverdueJobsTurn(t *testing.T) {
	policy := AutoPolicy()
	policy.PriorityAgingAfter = 2
	l, err := New(Config{TotalCores: 1, TokenGen: sequentialTokens(), Scheduling: policy})
	if err != nil {
		t.Fatal(err)
	}
	holder := mustGrant(t, l, Request{ID: "holder", Cores: 1})
	first := nodeOf("run", "old")
	mustQueue(t, l, Request{ID: first, Cores: 1, Rank: 1})
	mustQueue(t, l, Request{ID: nodeOf("other", "urgent"), Cores: 1, Priority: 5})
	mustQueue(t, l, Request{ID: nodeOf("run", "new"), Cores: 1, Rank: 9})
	if got := grantOrder(t, l, holder, "holder"); len(got) != 3 || got[0] != first {
		t.Fatalf("grant order = %v, want overdue %q first", got, first)
	}
}
