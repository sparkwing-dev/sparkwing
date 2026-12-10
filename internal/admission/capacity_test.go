package admission

import (
	"fmt"
	"math/rand"
	"testing"
)

// The model uses only submitted hard charges, releases, and externally set limits.
func TestGrantCapacityAgainstLeaseBook(t *testing.T) {
	const capacity = 2500
	for seed := int64(0); seed < 25; seed++ {
		rng := rand.New(rand.NewSource(seed))
		l, err := New(Config{TotalCores: 2.5, TotalMemoryBytes: 1024})
		if err != nil {
			t.Fatal(err)
		}
		type entry struct {
			lease  LeaseID
			name   string
			charge int64
		}
		var live []entry
		var held int64
		headroom := int64(capacity)
		for step := 0; step < 250; step++ {
			switch rng.Intn(5) {
			case 0:
				headroom = int64(rng.Intn(capacity + 501))
				if _, err := l.SetHeadroom(float64(headroom)/1000, 1024); err != nil {
					t.Fatal(err)
				}
			case 1:
				if len(live) > 0 {
					i := rng.Intn(len(live))
					e := live[i]
					if _, err := l.Release(e.lease, e.name); err != nil {
						t.Fatal(err)
					}
					held -= e.charge
					live = append(live[:i], live[i+1:]...)
				}
			case 2:
				l, err = Restore(l.Snapshot(), nil)
				if err != nil {
					t.Fatal(err)
				}
			default:
				id := fmt.Sprintf("request-%d", step)
				cost := int64(1 + rng.Intn(capacity))
				room := max(0, min(int64(capacity), headroom)-held)
				fits := held == 0 || cost <= room
				dec, events, err := l.Submit(Request{ID: id, Cores: float64(cost) / 1000, StrictCores: true})
				if err != nil || (dec.Kind == DecisionGranted) != fits {
					t.Fatalf("seed %d step %d: held %d headroom %d cost %d: %v %v", seed, step, held, headroom, cost, dec, err)
				}
				if !fits {
					if dec.Kind != DecisionQueued {
						t.Fatalf("request ended as %s", dec.Kind)
					}
					l.CancelWaiter(id)
					break
				}
				held += cost
				live = append(live, entry{dec.Lease.ID, id, cost})
				if len(events) != 1 || events[0].Capacity == nil {
					t.Fatalf("grant events = %+v", events)
				}
				ev := events[0].Capacity
				if ev.Before.MilliCores != room || ev.After.MilliCores != max(0, min(int64(capacity), headroom)-held) || ev.ChargeMilliCores != cost || (ev.Exception == "idle") != (cost > room) {
					t.Fatalf("seed %d step %d: %+v, model held %d room before %d charge %d", seed, step, ev, held, room, cost)
				}
			}
			s := l.Snapshot()
			if s.Held.MilliCores != held || s.Available.MilliCores != max(0, min(int64(capacity), headroom)-held) {
				t.Fatalf("seed %d step %d: held %d available %d", seed, step, s.Held.MilliCores, s.Available.MilliCores)
			}
		}
	}
}
