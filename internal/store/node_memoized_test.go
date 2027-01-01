package store

import (
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func TestNoReportSettlesAJobAsMemoized(t *testing.T) {
	tenant, request, _ := controllerPlanFixture(t, nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{ID: "job"}}})
	actor := controllerJobActor(t, tenant, request.RunID)
	ref := runspec.NodeRef{RunID: runspec.RunID(request.RunID), NodeID: "job"}
	for name, extra := range map[string]transitionExtra{
		"without a result": {},
		"with a result":    {Result: &runstate.NodeResult{Outcome: runstate.NodeMemoized}},
	} {
		if _, err := tenant.TransitionNode(t.Context(), nodeTransition{Ref: ref, Actor: actor, To: runstate.NodeMemoized, Cause: runstate.CauseReport, SourceAttempt: sourceAttempt(1), Extra: extra}); err == nil || err.Error() != "illegal transition running -> memoized by holder: illegal edge" {
			t.Errorf("a report %s that settles the job as memoized: %v", name, err)
		}
	}
	row, err := tenant.ReadNode(t.Context(), ref)
	if err != nil || row.Status != runstate.StatusRunning || row.Outcome != "" {
		t.Fatalf("refused reports left the job %s/%s: %v", row.Status, row.Outcome, err)
	}
}
