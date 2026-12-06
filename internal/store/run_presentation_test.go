package store

import (
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/race"
)

func TestListedRunProjectionAllocationBudget(t *testing.T) {
	s := new(Store)
	run := new(Run)
	request := []byte(`{}`)
	jobs := strings.Repeat(`"job":{"timeout":100},`, 999)
	spec := []byte(`{"declarations":{` + jobs + `"last":{}},"resolved":{"settings":{` + jobs + `"last":{}}}}`)
	project := func() {
		if _, err := s.decodeListedRun(run, request, spec); err != nil {
			t.Fatal(err)
		}
	}
	if race.Enabled {
		// perf: race instrumentation adds allocations, so only the non-race build checks the allocation budget.
		project()
		return
	}
	// safety: background goroutines can only add to the process-wide allocation count.
	allocations := testing.AllocsPerRun(20, project)
	for range 4 {
		allocations = min(allocations, testing.AllocsPerRun(20, project))
	}
	// perf: four allocations leave no room for a separate JSON scan of the envelope.
	// Recheck the projection budget when encoding/json changes its allocation behavior.
	if allocations > 4 {
		t.Fatalf("projecting a listed run allocated %.0f times, budget is 4", allocations)
	}
}
