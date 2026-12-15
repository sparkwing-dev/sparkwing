package nodehost_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/nodehost"
	"github.com/sparkwing-dev/sparkwing/internal/runners"
)

func TestRunnerFinishesBothRunsWhenAJobWaitsForCoresHoldingTheirGroupPermit(t *testing.T) {
	for _, localController := range []bool{false, true} {
		t.Run(fmt.Sprintf("local_controller=%t", localController), func(t *testing.T) {
			hosted := nodehost.CheckMachineWaitGroupHandoff(t, func(ctx context.Context, first, second func(context.Context) error) error {
				owners := &groupOwners{first: first, second: second}
				loop := runners.Loop{
					Config:     runners.LoopConfig{Version: "v1.0.0", MaxConcurrent: 1, MaxClaims: 2, Kinds: []capability.UnitKind{capability.UnitTrigger}, LocalController: localController},
					Controller: owners, Host: owners, CheckVersion: func(context.Context, string) error { return nil },
				}
				return loop.Run(ctx)
			})
			// safety: only a local owner resumes past an occupied slot, so only it lends the slot during the wait.
			if hosted != localController {
				t.Errorf("second run hosted while the first waited for cores: %t, want %t", hosted, localController)
			}
		})
	}
}
