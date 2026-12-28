package sparkwing

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func TestAMemoryRequestReachesThePlanInBytes(t *testing.T) {
	plan := NewPlan()
	Job(plan, "build", func(context.Context) error { return nil }).MemoryGB(1.5)
	Job(plan, "plain", func(context.Context) error { return nil })
	doc, err := json.Marshal(planDocument(plan))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(doc); strings.Count(got, `"memory_bytes"`) != 1 || !strings.Contains(got, `"memory_bytes":1610612736`) {
		t.Fatalf("plan = %s, want 1.5 GiB on build and nothing on plain", got)
	}
}

func TestAMemoryRequestMustBeAPositiveAmount(t *testing.T) {
	for _, gb := range []float64{0, -1, 1e-12, math.NaN(), math.Inf(1), 1e12} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("MemoryGB(%v) was accepted", gb)
				}
			}()
			Job(NewPlan(), "build", func(context.Context) error { return nil }).MemoryGB(gb)
		}()
	}
}
