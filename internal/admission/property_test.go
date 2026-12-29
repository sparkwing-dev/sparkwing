package admission

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"reflect"
	"testing"
	"time"
)

type ledgerTrace struct {
	Events []Event
	Final  Snapshot
}

func TestLedger_RandomSequencesPreserveInvariantsAndConverge(t *testing.T) {
	for seed := int64(0); seed < 25; seed++ {
		t.Run(fmt.Sprintf("seed-%02d", seed), func(t *testing.T) {
			runRandomSequence(t, seed)
		})
	}
}

func TestLedger_RandomSequencesAreDeterministic(t *testing.T) {
	for seed := int64(0); seed < 10; seed++ {
		t.Run(fmt.Sprintf("seed-%02d", seed), func(t *testing.T) {
			first := runRandomSequence(t, seed)
			second := runRandomSequence(t, seed)
			if !reflect.DeepEqual(first, second) {
				t.Fatal("same seed produced a different event trace or final state")
			}
		})
	}
}

func TestLedger_AdaptivePoliciesPreserveInvariantsAcrossRandomSequences(t *testing.T) {
	policies := map[string]SchedulingPolicy{
		"auto": AutoPolicy(),
		"custom": {
			BackfillDelay: map[WorkloadClass]time.Duration{
				ClassCritical: 500 * time.Millisecond, ClassInteractive: 3 * time.Second,
				classNormal: 7 * time.Second, classBatch: 15 * time.Second,
			},
			ClassWeight: map[WorkloadClass]int{
				ClassCritical: 20, ClassInteractive: 10, classNormal: 3, classBatch: 0,
			},
			AgingEvery: 2,
			Burst:      BurstPolicy{MaxCores: 1.5, MaxP99: 3 * time.Second, MinSamples: 2},
		},
	}
	for name, policy := range policies {
		for seed := int64(0); seed < 50; seed++ {
			t.Run(fmt.Sprintf("%s-seed-%02d", name, seed), func(t *testing.T) {
				runRandomSequenceWithPolicy(t, seed, policy)
			})
		}
	}
}

func runRandomSequence(t *testing.T, seed int64) ledgerTrace {
	return runRandomSequenceWithPolicy(t, seed, arrivalOrderPolicy())
}

func runRandomSequenceWithPolicy(t *testing.T, seed int64, policy SchedulingPolicy) ledgerTrace {
	t.Helper()
	rng := rand.New(rand.NewSource(seed))
	tokens := sequentialTokens()
	totalCores := 1 + float64(rng.Intn(15))*0.5
	totalMemory := uint64(1+rng.Intn(64)) * 128
	l, err := New(Config{TotalCores: totalCores, TotalMemoryBytes: totalMemory, TokenGen: tokens, Scheduling: policy})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	var all []Event
	var lastSeq uint64
	record := func(events []Event) {
		t.Helper()
		for _, ev := range events {
			if ev.Seq != lastSeq+1 {
				t.Fatalf("event seq %d after %d: %+v", ev.Seq, lastSeq, ev)
			}
			lastSeq = ev.Seq
			all = append(all, ev)
		}
	}

	nextID := 0
	for op := 0; op < 300; op++ {
		switch p := rng.Intn(100); {
		case p < 45:
			nextID++
			record(randomSubmit(t, l, rng, nextID, totalCores, totalMemory))
		case p < 72:
			record(randomRelease(t, l, rng))
		case p < 82:
			record(randomSetPriority(t, l, rng))
		case p < 90:
			events, err := l.SetHeadroom(float64(rng.Intn(int(totalCores*2)+1))*0.5, uint64(rng.Intn(int(totalMemory)+1)))
			if err != nil {
				t.Fatalf("SetHeadroom: %v", err)
			}
			record(events)
		default:
			l = restoredCopy(t, l, tokens, policy)
		}
		l.mustHoldInvariants()
	}

	events, err := l.SetHeadroom(totalCores, totalMemory)
	if err != nil {
		t.Fatalf("SetHeadroom: %v", err)
	}
	record(events)
	for {
		snap := l.Snapshot()
		if len(snap.Leases) == 0 {
			if len(snap.Waiters) != 0 {
				t.Fatalf("empty ledger still queues waiters: %+v", snap.Waiters)
			}
			break
		}
		record(mustRelease(t, l, snap.Leases[0].ID))
	}
	return ledgerTrace{Events: all, Final: l.Snapshot()}
}

func randomSubmit(t *testing.T, l *Ledger, rng *rand.Rand, n int, totalCores float64, totalMemory uint64) []Event {
	t.Helper()
	req := Request{
		ID:            fmt.Sprintf("req-%d", n),
		Cores:         float64(rng.Intn(int(totalCores*2)+2)) * 0.5,
		MemoryBytes:   uint64(rng.Intn(int(totalMemory) + 1)),
		Class:         []WorkloadClass{ClassCritical, ClassInteractive, classNormal, classBatch}[rng.Intn(4)],
		ExpectedP99MS: int64(rng.Intn(5001)),
		BurstCores:    rng.Intn(5) == 0,
	}
	d, events, err := l.Submit(req)
	if err != nil {
		if !errors.Is(err, ErrNeverAdmissible) {
			t.Fatalf("Submit(%q): %v", req.ID, err)
		}
		return nil
	}
	switch d.Kind {
	case DecisionGranted:
		if d.Lease.ID == "" || d.Lease.Token == "" {
			t.Fatalf("granted without a lease: %+v", d)
		}
	case DecisionQueued:
		if d.Position < 0 {
			t.Fatalf("queued at negative position: %+v", d)
		}
	default:
		t.Fatalf("unknown decision kind %q", d.Kind)
	}
	return events
}

func randomRelease(t *testing.T, l *Ledger, rng *rand.Rand) []Event {
	t.Helper()
	snap := l.Snapshot()
	if len(snap.Leases) == 0 {
		return nil
	}
	ls := snap.Leases[rng.Intn(len(snap.Leases))]
	return mustRelease(t, l, ls.ID)
}

func randomSetPriority(t *testing.T, l *Ledger, rng *rand.Rand) []Event {
	t.Helper()
	snap := l.Snapshot()
	if len(snap.Waiters) == 0 {
		return nil
	}
	target := snap.Waiters[rng.Intn(len(snap.Waiters))]
	runID := target.RequestID
	if target.OwnerID != "" && rng.Intn(2) == 0 {
		runID = target.OwnerID
	}
	changed, events := l.SetPriority(runID, rng.Intn(7)-3)
	if changed < 0 || changed > len(snap.Waiters) {
		t.Fatalf("SetPriority(%q) changed %d of %d waiters", runID, changed, len(snap.Waiters))
	}
	return events
}

func restoredCopy(t *testing.T, l *Ledger, tokens func() string, policy SchedulingPolicy) *Ledger {
	t.Helper()
	snap := l.Snapshot()
	data, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded Snapshot
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	restored, err := Restore(decoded, tokens)
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	restored.SetSchedulingPolicy(policy)
	if got := restored.Snapshot(); !reflect.DeepEqual(snap, got) {
		t.Fatalf("mid-sequence restore diverged:\n got %+v\nwant %+v", got, snap)
	}
	return restored
}
