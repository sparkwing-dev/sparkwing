package store

import (
	"encoding/json"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func TestPrepareCompactExchangeRefusesIneligiblePlans(t *testing.T) {
	for _, name := range []string{"eligible", "generator", "approval", "retry", "protected", "host dispatch"} {
		t.Run(name, func(t *testing.T) {
			request := runspec.SealedRequest{Version: 1, RunID: "run", Hash: "request", Request: runspec.Request{Team: "team", Dispatch: runspec.DispatchController}}
			spec := runspec.Spec{Version: 1, Hash: "spec", PlanHash: "plan", Request: request}
			spec.Resolved.SecretRegistration.Version = 1
			spec.Resolved.Settings.Jobs = map[string]runspec.JobExecutionSettings{"job": {}}
			plan := nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{ID: "job"}}}
			switch name {
			case "generator":
				plan.Jobs[0].Closures.Generate = []string{"generated"}
			case "approval":
				plan.Jobs[0].Approval = &nodewire.ApprovalSpec{}
			case "retry":
				spec.Request.Request.Lineage.RetryOf = "original"
			case "protected":
				plan.Jobs[0].Arguments = []nodewire.ArgumentDescription{{Name: "password", Secret: true}}
			case "host dispatch":
				spec.Request.Request.Dispatch = runspec.DispatchHost
			}
			marshal := func(value any) []byte {
				raw, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				return raw
			}
			shared, root, proofs, err := prepareCompactExchange("team", "run", spec, plan, marshal(spec), marshal(plan))
			if err != nil {
				t.Fatal(err)
			}
			if name == "eligible" && (len(shared) == 0 || root == "" || len(proofs) != 1) {
				t.Fatal("eligible plan has no projection")
			}
			if name != "eligible" && (len(shared) != 0 || root != "" || len(proofs) != 0) {
				t.Fatal("ineligible plan admitted a compact projection")
			}
		})
	}
}
