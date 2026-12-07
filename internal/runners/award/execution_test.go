package runners_test

import (
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"

	runners "github.com/sparkwing-dev/sparkwing/internal/runners/award"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

func TestAwardShapeSeparatesEvalLeaseFromSource(t *testing.T) {
	for _, delivery := range []capability.DeliveryPurpose{capability.DeliveryBootstrap, capability.DeliveryDirect} {
		for _, generation := range []int64{0, 7} {
			unit := controllerwire.ClaimedUnit{Unit: capability.UnitEval, Purpose: capability.PurposeEval, Delivery: delivery, UnitID: "eval", RunID: "run", JobID: "source", SourceGeneration: generation, LeaseExpiresAt: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC), Request: runspec.SealedRequest{RunID: "origin", Request: runspec.Request{Team: "team"}}, Engine: &engineid.Identity{Version: "v1"}, Binding: capability.Binding{Kind: capability.BindingNode, RunID: "run", NodeID: "source", Generation: generation, Expansion: &capability.LeaseRef{Kind: capability.UnitEval, ID: "eval", Holder: "eval-holder", Generation: 3}}}
			unit.Accepted = &controllerwire.PlanAccepted{Spec: runspec.Spec{Request: unit.Request, Resolved: runspec.Resolved{Engine: *unit.Engine}}}
			if err := runners.ValidateAward(unit, delivery); err != nil {
				t.Fatalf("valid independent source and eval lease: %v", err)
			}
			for name, mutate := range map[string]func(*controllerwire.ClaimedUnit){
				"missing_lease":   func(u *controllerwire.ClaimedUnit) { u.Binding.Expansion = nil },
				"missing_holder":  func(u *controllerwire.ClaimedUnit) { u.Binding.Expansion.Holder = "" },
				"source_mismatch": func(u *controllerwire.ClaimedUnit) { u.SourceGeneration++ },
				"different_lease": func(u *controllerwire.ClaimedUnit) { u.Binding.Expansion.ID = "other" },
			} {
				t.Run(string(delivery)+"/"+name, func(t *testing.T) {
					changed := unit
					lease := *unit.Binding.Expansion
					changed.Binding.Expansion = &lease
					mutate(&changed)
					if err := runners.ValidateAward(changed, delivery); err == nil {
						t.Fatal("invalid eval fence accepted")
					}
				})
			}
		}
	}
}

func TestValidateCompactBootstrapAward(t *testing.T) {
	engine := engineid.Identity{Version: "v1.2.3"}
	request := runspec.SealedRequest{RunID: "run", Request: runspec.Request{Team: "team"}}
	for _, tt := range []struct {
		name string
		edit func(*controllerwire.ClaimedUnit)
		want bool
	}{
		{"compact", func(*controllerwire.ClaimedUnit) {}, true},
		{"legacy", func(u *controllerwire.ClaimedUnit) {
			u.BootstrapSource = nil
			u.Accepted = &controllerwire.PlanAccepted{Spec: runspec.Spec{Request: request, Resolved: runspec.Resolved{Engine: engine}}}
		}, true},
		{"direct", func(u *controllerwire.ClaimedUnit) { u.Delivery = capability.DeliveryDirect }, false},
		{"eval", func(u *controllerwire.ClaimedUnit) { u.Unit = capability.UnitEval }, false},
		{"plan", func(u *controllerwire.ClaimedUnit) { u.Unit = capability.UnitPlan }, false},
		{"trigger", func(u *controllerwire.ClaimedUnit) { u.Unit = capability.UnitTrigger }, false},
		{"both formats", func(u *controllerwire.ClaimedUnit) {
			u.Accepted = &controllerwire.PlanAccepted{Spec: runspec.Spec{Request: request, Resolved: runspec.Resolved{Engine: engine}}}
		}, false},
		{"missing engine", func(u *controllerwire.ClaimedUnit) { u.BootstrapSource.Engine = nil }, false},
		{"different engine", func(u *controllerwire.ClaimedUnit) { u.BootstrapSource.Engine = &engineid.Identity{Version: "v2"} }, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			unit := controllerwire.ClaimedUnit{
				Unit: capability.UnitNode, Purpose: capability.PurposeWork, Delivery: capability.DeliveryBootstrap,
				UnitID: "unit", RunID: "run", JobID: "job", Request: request, Engine: &engine, Execution: &runspec.JobExecutionSettings{},
				Binding:         capability.Binding{Kind: capability.BindingNode, RunID: "run", NodeID: "job", Holder: "worker", Generation: 1},
				BootstrapSource: &controllerwire.BootstrapSource{Engine: &engine}, LeaseExpiresAt: time.Unix(1000, 0),
			}
			tt.edit(&unit)
			if err := runners.ValidateAward(unit, unit.Delivery); (err == nil) != tt.want {
				t.Fatalf("ValidateAward = %v, want success %t", err, tt.want)
			}
		})
	}
}
