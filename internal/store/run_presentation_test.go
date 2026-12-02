package store

import (
	"strings"
	"testing"
)

func TestListedRunProjectionAllocationBudget(t *testing.T) {
	s := new(Store)
	run := new(Run)
	request := []byte(`{}`)
	jobs := strings.Repeat(`"job":{"timeout":100},`, 999)
	spec := []byte(`{"declarations":{` + jobs + `"last":{}},"resolved":{"settings":{` + jobs + `"last":{}}}}`)
	allocations := testing.AllocsPerRun(20, func() {
		if _, err := s.decodeListedRun(run, request, spec); err != nil {
			t.Fatal(err)
		}
	})
	// The former second JSON scan allocated once more on this fixture.
	// Recheck both paths if encoding/json changes its allocation behavior.
	if allocations > 4 {
		t.Fatalf("projecting a listed run allocated %.0f times, budget is 4", allocations)
	}
}
