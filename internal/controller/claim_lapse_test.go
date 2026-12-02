package controller

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

func TestHeldClaimAwardsWhenTimeMakesAJobEligible(t *testing.T) {
	for _, scenario := range []string{"preference hold", "preferred runner liveness", "future readiness"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e, handler, raw := engineClaimHTTPFixture(t, []capability.Grant{capability.NodesClaim}, teststore.WithClock(time.Now))
				e.ClaimWake = e.Store
				start := time.Now()
				const lapse = 2 * time.Second
				ready := start
				if scenario == "future readiness" {
					ready = start.Add(lapse)
				} else {
					engineHTTPRoot(t, e, "a", "preferred", []capability.Grant{capability.NodesClaim})
					if err := e.Store.AsOperator().RecordRunnerPoll(t.Context(), store.UnitDemand{CapabilityPrefix: "preferred", Labels: []string{"gpu"}, Kinds: []capability.UnitKind{capability.UnitNode}}); err != nil {
						t.Fatal(err)
					}
					hold, liveness := lapse, time.Minute
					if scenario == "preferred runner liveness" {
						liveness, hold = lapse, time.Minute
					}
					handler = e.Server.WithLocalFirstPlacement([]string{"gpu"}, hold, liveness).Handler()
				}
				engineSQL(t, e.Store, `UPDATE nodes SET ready_at=?,queue_started_at=?`, ready.UnixNano(), ready.UnixNano())
				f := claimHoldFixture{e: e, h: handler, raw: raw}
				response := <-f.claim(t.Context(), "/api/v1/runners/claim", controllerwire.MaxClaimWait)
				elapsed := time.Since(start)
				if job := claimedJob(t, response); job == nil || job.JobID != "job" || elapsed < lapse || elapsed > lapse+time.Millisecond {
					t.Fatalf("claim after %s: %v (elapsed %s)", scenario, job != nil, elapsed)
				}
			})
		})
	}
}
