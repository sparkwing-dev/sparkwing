package wingd

import (
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/admission"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func TestQueuedLocalJobsKeepTheirRunsOrderBetweenJobs(t *testing.T) {
	policy := AdmissionPolicy{Mode: admission.ModeAuto, Scheduling: admission.AutoPolicy()}
	d := configuredHandlerDaemon(t, Config{AdmissionPolicy: &policy}, 1)
	d.ledger.SetSchedulingPolicy(policy.Scheduling)
	job := func(run, node string) AdmissionHTTPState {
		t.Helper()
		return policyRequest(t, d, wingwire.AdmissionRequest{
			RunID:     wingwire.NodeHostParticipant(run, node),
			Resources: wingwire.HostResources{Cores: 1},
		})
	}
	older := job("older", "prepare")
	newer := job("newer", "prepare")
	if older.Grant == nil || newer.Queued == nil {
		t.Fatal("expected the older run to start and the newer run to wait")
	}
	policyRelease(t, d, older.ID)
	blocker := job("unrelated", "compile")
	policyRelease(t, d, newer.ID)
	if blocker.Queued == nil {
		t.Fatal("expected the unrelated job to wait before the newer run released")
	}

	newerReady := job("newer", "build")
	olderReady := job("older", "build")
	if newerReady.Queued == nil || olderReady.Queued == nil {
		t.Fatal("expected both build jobs to be waiting")
	}
	policyRelease(t, d, blocker.ID)
	leases := d.ledger.Snapshot().Leases
	if len(leases) != 1 || leases[0].RequestID != string(wingwire.NodeHostParticipant("older", "build")) {
		t.Fatalf("equal-score jobs should favor the earlier run: got leases %+v", leases)
	}
}
