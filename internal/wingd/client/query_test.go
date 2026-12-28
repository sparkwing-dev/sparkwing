package client

import (
	"testing"

	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func TestJobFitsWaitsOnlyWhenTheChargeCannotFit(t *testing.T) {
	twoCores := func(held, available float64) []wingwire.ResourceState {
		return []wingwire.ResourceState{
			{Key: "cores", Capacity: 2, Held: held, Reserved: 0.4, Available: available},
			{Key: "memory", Capacity: 1 << 30, Available: 1 << 30},
		}
	}
	budget := &wingwire.BudgetState{Cores: 1.5, MachineCores: 16}
	for _, tc := range []struct {
		name  string
		state wingwire.QueueState
		cores float64
		want  bool
	}{
		{"a fraction of a core left refuses a one-core job", wingwire.QueueState{Resources: twoCores(1, 0.6)}, 1, false},
		{"an undeclared job is charged one core", wingwire.QueueState{Resources: twoCores(1, 0.6)}, 0, false},
		{"a fraction of a core left admits a job that fits it", wingwire.QueueState{Resources: twoCores(1, 0.6)}, 0.5, true},
		{"exactly the charge left fits", wingwire.QueueState{Resources: twoCores(0.6, 1)}, 1, true},
		{"an idle machine fits an oversized job", wingwire.QueueState{Resources: twoCores(0, 1.6)}, 4, true},
		{"a budget below the machine reserve still refuses a fraction of a core", wingwire.QueueState{Budget: budget, Resources: []wingwire.ResourceState{{Key: "cores", Capacity: 1.5, Held: 1, Reserved: 3.2, Available: 0.5}}}, 1, false},
		{"an oversized job is judged at the room the ledger has", wingwire.QueueState{Budget: budget, Resources: []wingwire.ResourceState{{Key: "cores", Capacity: 1.5, Reserved: 3.2, Available: 1.5}, {Key: "db", Capacity: 1, Held: 1}}}, 4, true},
		{"a request is rounded to whole millicores as the ledger rounds it", wingwire.QueueState{Resources: twoCores(1.1, 0.5)}, 0.5004, true},
		{"a request just over the free millicores still waits", wingwire.QueueState{Resources: twoCores(1.1, 0.5)}, 0.5006, false},
		{"room above the machine's grantable cores, as during a capacity refresh, leaves the clamp unknown", wingwire.QueueState{Resources: []wingwire.ResourceState{{Key: "cores", Capacity: 8, Held: 1, Reserved: 3.2, Available: 7}}}, 7.5, true},
		{"a semaphore named cores is not the host CPU row", wingwire.QueueState{Resources: append(twoCores(0.5, 1.1), wingwire.ResourceState{Key: "cores", Capacity: 1, Held: 1})}, 1, true},
		{"a busy machine refuses an oversized job", wingwire.QueueState{Resources: twoCores(0.4, 1.2)}, 4, false},
		{"a waiter on cores cannot prove a smaller job will not backfill", wingwire.QueueState{Resources: twoCores(0.5, 1.1), Waiters: []wingwire.Waiter{{RunID: "ahead", WaitingOn: []string{"cores"}}}}, 1, true},
		{"no room at all refuses any charge", wingwire.QueueState{Resources: twoCores(1.6, 0)}, 0.1, false},
		{"admission off charges nothing", wingwire.QueueState{AdmissionMode: "off", Resources: twoCores(1.6, 0)}, 1, true},
		{"with no cores held the clamped charge cannot be bounded, so the job may fit", wingwire.QueueState{Resources: append(twoCores(0, 0.5), wingwire.ResourceState{Key: "db", Capacity: 1, Held: 1})}, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := JobFits(tc.state, wingwire.HostResources{Cores: tc.cores}); got != tc.want {
				t.Fatalf("JobFits(%+v, %v) = %t, want %t", tc.state, tc.cores, got, tc.want)
			}
		})
	}
}

func TestJobFitsWaitsForDeclaredMemory(t *testing.T) {
	const gib = 1 << 30
	host := func(heldCores, heldMemory, available float64) []wingwire.ResourceState {
		return []wingwire.ResourceState{
			{Key: "cores", Capacity: 8, Held: heldCores, Available: 8 - heldCores},
			{Key: "memory", Capacity: 16 * gib, Held: heldMemory, Reserved: 4 * gib, Available: available},
		}
	}
	budget := &wingwire.BudgetState{MemoryBytes: 6 * gib, MachineMemoryBytes: 16 * gib}
	budgeted := []wingwire.ResourceState{{Key: "cores", Capacity: 8, Held: 1, Available: 7}, {Key: "memory", Capacity: 6 * gib, Reserved: 4 * gib, Available: 6 * gib}}
	for _, tc := range []struct {
		name   string
		state  wingwire.QueueState
		memory int64
		want   bool
	}{
		{"exactly the memory left fits", wingwire.QueueState{Resources: host(1, 8*gib, 4*gib)}, 4 * gib, true},
		{"one byte more waits", wingwire.QueueState{Resources: host(1, 8*gib, 4*gib)}, 4*gib + 1, false},
		{"memory used by other programs is not free", wingwire.QueueState{Resources: host(1, 0, 2*gib)}, 4 * gib, false},
		{"a job that asks for none ignores full memory", wingwire.QueueState{Resources: host(1, 12*gib, 0)}, 0, true},
		{"an oversized job needs all the grantable memory", wingwire.QueueState{Resources: host(1, 0, 12*gib)}, 64 * gib, true},
		{"an oversized job waits for a reservation", wingwire.QueueState{Resources: host(1, 1*gib, 11*gib)}, 64 * gib, false},
		{"an oversized job is judged at the budget", wingwire.QueueState{Budget: budget, Resources: budgeted}, 64 * gib, true},
		{"an oversized job under a budget waits for a reservation", wingwire.QueueState{Budget: budget, Resources: []wingwire.ResourceState{{Key: "cores", Capacity: 8, Held: 1, Available: 7}, {Key: "memory", Capacity: 6 * gib, Held: 1 * gib, Reserved: 4 * gib, Available: 5 * gib}}}, 64 * gib, false},
		{"room above the grantable memory leaves the clamp unknown", wingwire.QueueState{Resources: host(1, 2*gib, 11*gib)}, 64 * gib, true},
		{"an idle machine fits any job", wingwire.QueueState{Resources: host(0, 0, 1*gib)}, 64 * gib, true},
		{"admission off charges nothing", wingwire.QueueState{AdmissionMode: "off", Resources: host(1, 12*gib, 0)}, 4 * gib, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := JobFits(tc.state, wingwire.HostResources{MemoryBytes: tc.memory}); got != tc.want {
				t.Fatalf("JobFits(%+v, %d) = %t, want %t", tc.state, tc.memory, got, tc.want)
			}
		})
	}
}

func TestGrantableCoresHonorsTheMachineBudgetAndHeadroom(t *testing.T) {
	host := wingwire.ResourceState{Key: "cores", Capacity: 16, Reserved: 1.5}
	for _, tc := range []struct {
		name  string
		state wingwire.QueueState
		cores float64
		known bool
	}{
		{"host less reserve", wingwire.QueueState{Resources: []wingwire.ResourceState{host}}, 14.5, true},
		{"budget below the host", wingwire.QueueState{Resources: []wingwire.ResourceState{host}, Budget: &wingwire.BudgetState{Cores: 4, MachineCores: 16}}, 4, true},
		{"admission off", wingwire.QueueState{AdmissionMode: "off", Resources: []wingwire.ResourceState{host}}, 0, false},
		{"no host cores", wingwire.QueueState{}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cores, known := GrantableCores(tc.state)
			if cores != tc.cores || known != tc.known {
				t.Fatalf("GrantableCores = %v, %v; want %v, %v", cores, known, tc.cores, tc.known)
			}
		})
	}
}
