package controller

import (
	"context"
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

type skewClaimWake struct {
	ClaimWake
	searches int
	cancel   context.CancelFunc
}

func (w *skewClaimWake) NextCommit() <-chan struct{} {
	w.searches++
	if w.searches > 3 {
		w.cancel()
	}
	return w.ClaimWake.NextCommit()
}

func TestHeldClaimUsesItsStoreClockAcrossSkew(t *testing.T) {
	for _, skew := range []time.Duration{-20 * time.Second, -50 * time.Millisecond, 50 * time.Millisecond, 20 * time.Second} {
		t.Run(skew.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				storeClock := func() time.Time { return time.Now().Add(skew) }
				e, _, raw := engineClaimHTTPFixture(t, []capability.Grant{capability.NodesClaim}, teststore.WithClock(storeClock))
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				wake := &skewClaimWake{ClaimWake: e.Store, cancel: cancel}
				e.ClaimWake = wake
				engineHTTPRoot(t, e, "a", "preferred", []capability.Grant{capability.NodesClaim})
				if err := e.Store.AsOperator().RecordRunnerPoll(t.Context(), store.UnitDemand{CapabilityPrefix: "preferred", Labels: []string{"gpu"}, Kinds: []capability.UnitKind{capability.UnitNode}}); err != nil {
					t.Fatal(err)
				}
				const hold = 2 * time.Second
				ready := storeClock().UnixNano()
				engineSQL(t, e.Store, `UPDATE nodes SET ready_at=?,queue_started_at=?`, ready, ready)
				f := claimHoldFixture{e: e, h: e.Server.WithLocalFirstPlacement([]string{"gpu"}, hold, time.Minute).Handler(), raw: raw}
				start := time.Now()
				response := <-f.claim(ctx, "/api/v1/runners/claim", controllerwire.MaxClaimWait)
				elapsed := time.Since(start)
				if wake.searches != 2 || elapsed < hold || elapsed > hold+time.Second {
					t.Fatalf("skew %s: %d searches, %s elapsed", skew, wake.searches, elapsed)
				}
				if unit := claimedJob(t, response); unit == nil || unit.JobID != "job" {
					t.Fatal("held claim did not award the job")
				}
			})
		})
	}
}
