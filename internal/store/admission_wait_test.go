package store

import (
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

func TestRunViewExplainsMachineAdmissionUntilGrant(t *testing.T) {
	for _, status := range []runstate.NodeStatus{runstate.StatusPending, runstate.StatusRunning} {
		t.Run(string(status), func(t *testing.T) {
			tenant, _, _ := stateFixture(t)
			if status == runstate.StatusPending {
				rewriteSchemaExec(t, tenant.s.db, `UPDATE nodes SET status='pending',started_at=NULL WHERE team='a' AND run_id='run'`)
			}
			for _, kind := range []string{runstate.EventAdmissionQueued, runstate.EventAdmissionGranted} {
				if err := tenant.AppendEvent(t.Context(), "run", "job", kind, []byte(`{"blocking_reason":"needs 2 cores, 1 available","position":2}`)); err != nil {
					t.Fatal(err)
				}
				view, err := tenant.ReadRunView(t.Context(), "run")
				if err != nil {
					t.Fatal(err)
				}
				node := view.Snapshot.Nodes[0]
				if node.Status != status || strings.Contains(node.StatusDetail, "needs 2 cores, 1 available") != (kind == runstate.EventAdmissionQueued) {
					t.Fatalf("%s: status=%s detail=%q", kind, node.Status, node.StatusDetail)
				}
			}
		})
	}
}

func TestRunningJobIgnoresMachineWaitFromBeforeItsAttempt(t *testing.T) {
	tenant, clock, _ := stateFixture(t)
	*clock = clock.Add(-2 * time.Minute)
	if err := tenant.AppendEvent(t.Context(), "run", "job", runstate.EventAdmissionQueued, []byte(`{"blocking_reason":"previous claim"}`)); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(2 * time.Minute)
	view, err := tenant.ReadRunView(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	if detail := view.Snapshot.Nodes[0].StatusDetail; detail != "" {
		t.Fatalf("running attempt inherited a stale wait: %q", detail)
	}
}
