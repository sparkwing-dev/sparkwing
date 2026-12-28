package wingd

import (
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/admission"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

type fixedMemorySampler map[int]uint64

func (fixedMemorySampler) CPUUsage(int) (ProcUsage, bool) { return ProcUsage{}, false }

func (s fixedMemorySampler) ProcessUsage(pid int) *wingwire.ProcessUsage {
	memory, measured := s[pid]
	if !measured {
		memory = 4 << 30
	}
	return &wingwire.ProcessUsage{MemoryMeasured: measured, CurrentMemoryBytes: memory}
}

func TestAMemoryReservationHoldsUntilItsJobUsesIt(t *testing.T) {
	const gib = 1 << 30
	tests := []struct {
		name         string
		inUse        uint64
		used         fixedMemorySampler
		wantExternal float64
	}{
		{"nothing used yet", 6 * gib, fixedMemorySampler{1: 0}, 6 * gib},
		{"not measured yet", 6 * gib, fixedMemorySampler{}, 6 * gib},
		{"partly used", 7 * gib, fixedMemorySampler{1: 1 * gib}, 6 * gib},
		{"fully used", 10 * gib, fixedMemorySampler{1: 4 * gib}, 6 * gib},
		{"used past the reservation", 11 * gib, fixedMemorySampler{1: 5 * gib}, 7 * gib},
		{"another job without a reservation", 9 * gib, fixedMemorySampler{1: 0, 2: 3 * gib}, 9 * gib},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := newHeadroomDaemon(t, 8, 0)
			d.sampler = &countingHostSampler{stat: HostStat{
				TotalCores: 8, TotalMemoryBytes: ledgerMemory, FreeMemoryBytes: ledgerMemory - tc.inUse, MemoryMeasured: true,
			}}
			d.procSampler = tc.used
			for pid, req := range map[int]admission.Request{1: {ID: "reserved", Cores: 1, MemoryBytes: 4 * gib}, 2: {ID: "plain", Cores: 1}} {
				dec, _, err := d.ledger.Submit(req)
				if err != nil || dec.Kind != admission.DecisionGranted {
					t.Fatalf("submit %s = %s, %v", req.ID, dec.Kind, err)
				}
				d.byRun[req.ID] = &conn{runID: req.ID, role: roleHolder, pid: pid}
			}

			d.refreshHeadroom()

			if got := queueRow(t, queueState(t, d), "memory").External; got != tc.wantExternal {
				t.Errorf("external memory = %v GiB, want %v", got/gib, tc.wantExternal/gib)
			}
		})
	}
}
