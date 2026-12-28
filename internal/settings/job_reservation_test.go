package settings

import (
	"testing"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

func TestAJobsReservationsReachItsExecutionSettings(t *testing.T) {
	cores, memory := 2.0, int64(8<<30)
	result, err := ResolvePlan(PlanInputs{
		Declarations: runspec.CheckoutDeclarations{Version: runspec.CheckoutDeclarationsVersion},
		Plan:         nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{ID: "build", Cores: &cores, MemoryBytes: &memory}}},
		Context:      Context{Local: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := result.Jobs["build"]; got.Cores != cores || got.MemoryBytes != memory {
		t.Fatalf("reservations = %v cores, %d bytes, want %v and %d", got.Cores, got.MemoryBytes, cores, memory)
	}
}
