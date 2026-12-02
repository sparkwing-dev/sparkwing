package store

import (
	"errors"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

func checkTimedAward(t *testing.T, s *Store, demand UnitDemand, clock *time.Time, due time.Time) UnitClaim {
	t.Helper()
	demand.WakeBefore = clock.Add(10 * time.Second)
	signal := s.NextCommit()
	claim, err := s.AsOperator().ClaimUnit(t.Context(), demand)
	if !errors.Is(err, ErrNotFound) || !claim.WakeAt.Equal(due) {
		t.Fatalf("blocked claim wake=%s want=%s err=%v", claim.WakeAt, due, err)
	}
	select {
	case <-signal:
		t.Fatal("the blocked search committed a write")
	default:
	}
	*clock = due
	claim, err = s.AsOperator().ClaimUnit(t.Context(), demand)
	if err != nil {
		t.Fatal(err)
	}
	return claim
}

func TestClaimWaitUsesFutureTriggerAndPlanAvailability(t *testing.T) {
	for _, kind := range []capability.UnitKind{capability.UnitTrigger, capability.UnitPlan} {
		t.Run(string(kind), func(t *testing.T) {
			s, demand := unitClaimFixture(t)
			now := s.now()
			s.clock = func() time.Time { return now }
			due := now.Add(2 * time.Second)
			if kind == capability.UnitPlan {
				rewriteSchemaExec(t, s.db, `UPDATE runs SET dispatch='controller' WHERE team='a' AND id='run'`)
			}
			rewriteSchemaExec(t, s.db, `UPDATE triggers SET unit_kind=?,available_at=? WHERE team='a' AND id='run'`, kind, due.UnixNano())
			indexFixtureUnit(t, s, "a", UnitRef{Kind: kind, RunID: "run"})
			demand.Kinds = []capability.UnitKind{kind}
			demand.Target = nil
			if claim := checkTimedAward(t, s, demand, &now, due); claim.Kind != kind || claim.RunID != "run" {
				t.Fatalf("claim: %+v", claim)
			}
		})
	}
}

func TestClaimWaitUsesCapacityHolderLease(t *testing.T) {
	s, demand := cachedClaimGroupFixture(t, 1)
	addCachedClaimJob(t, s, "blocked", 2, 1, 1, nil)
	now := s.now()
	s.clock = func() time.Time { return now }
	due := now.Add(2 * time.Second)
	rewriteSchemaExec(t, s.db, `UPDATE concurrency_holders SET lease_expires_at=?`, due.UnixNano())
	if claim := checkTimedAward(t, s, demand, &now, due); claim.NodeID != "blocked" {
		t.Fatalf("claim: %+v", claim)
	}
}

func TestClaimWaitUsesCapacityWaiterLeaseAndTimeout(t *testing.T) {
	for _, expires := range []string{"lease", "queue timeout"} {
		t.Run(expires, func(t *testing.T) {
			s, demand := cachedClaimGroupFixture(t, 1)
			rewriteSchemaExec(t, s.db, `DELETE FROM concurrency_holders`)
			now := s.now()
			s.clock = func() time.Time { return now }
			due, lease := now.Add(2*time.Second), now.Add(2*time.Second)
			var timeout *int64
			if expires == "queue timeout" {
				lease = now.Add(time.Minute)
				timeout = new(int64)
				*timeout = 2000
			}
			addCachedClaimJob(t, s, "earlier", 2, 1, 1, timeout)
			addCachedClaimJob(t, s, "later", 3, 1, 1, nil)
			rewriteSchemaExec(t, s.db, `UPDATE nodes SET execution_json=? WHERE team='a' AND run_id='run' AND node_id='earlier'`, []byte(`{"requires":{"value":["missing"]},"concurrency":[{"group":"scan","scope":"global","capacity":1,"cost":1,"on_limit":"queue","queue_timeout_ms":2000}]}`))
			indexFixtureUnit(t, s, "a", UnitRef{Kind: capability.UnitNode, RunID: "run", NodeID: "earlier"})
			key := runspec.ConcurrencyKey("job", "global", "", "scan")
			rewriteSchemaExec(t, s.db, `INSERT INTO concurrency_waiters(team,key,run_id,node_id,holder_id,arrived_at,policy,cost,declared_capacity,lease_expires_at,generation) VALUES('a',?,'run','earlier','run/earlier',?,'queue',1,1,?,1)`, key, now.UnixNano(), lease.UnixNano())
			if claim := checkTimedAward(t, s, demand, &now, due); claim.NodeID != "later" {
				t.Fatalf("claim: %+v", claim)
			}
		})
	}
}

func TestClaimWaitUsesPreferredCredentialExpiry(t *testing.T) {
	s, demand := unitClaimFixture(t)
	now := s.now()
	s.clock = func() time.Time { return now }
	due := now.Add(2 * time.Second)
	preferred := authorityRoot("preferred", "a")
	preferred.Grants = []capability.Grant{capability.NodesClaim}
	preferred.ExpiresAt = &due
	authorityPersist(t, s, preferred)
	rewriteSchemaExec(t, s.db, `UPDATE nodes SET ready_at=?,queue_started_at=? WHERE team='a' AND run_id='run'`, now.UnixNano(), now.UnixNano())
	if err := s.AsOperator().RecordRunnerPoll(t.Context(), UnitDemand{CapabilityPrefix: preferred.Prefix, Labels: []string{"team-4cpu", "gpu"}, Kinds: []capability.UnitKind{capability.UnitNode}}); err != nil {
		t.Fatal(err)
	}
	ctx := WithClaimPlacement(t.Context(), ClaimPlacement{Preferences: []PlacementPreference{{Prefers: []string{"gpu"}, Hold: time.Minute}, {}}, Liveness: time.Minute})
	demand.Target, demand.Kinds = nil, []capability.UnitKind{capability.UnitNode}
	demand.WakeBefore = now.Add(10 * time.Second)
	claim, err := s.AsOperator().ClaimUnit(ctx, demand)
	if !errors.Is(err, ErrNotFound) || !claim.WakeAt.Equal(due) {
		t.Fatalf("credential wake=%s want=%s err=%v", claim.WakeAt, due, err)
	}
	now = due
	if claim, err = s.AsOperator().ClaimUnit(ctx, demand); err != nil || claim.NodeID != "job" {
		t.Fatalf("claim after credential expiry: %+v %v", claim, err)
	}
}

func TestClaimWaitUsesCloudStandingAgeAndIncidentCooldown(t *testing.T) {
	for _, incident := range []bool{false, true} {
		name := "paid history"
		if incident {
			name = "incident cooldown"
		}
		t.Run(name, func(t *testing.T) {
			s, demand, now := meteredUnitFixture(t, true)
			due := now.Add(2 * time.Second)
			since := due.Add(-30 * 24 * time.Hour)
			paid := since
			if incident {
				paid = since.Add(-time.Hour)
				rewriteSchemaExec(t, s.db, `INSERT INTO credit_freezes(dispute_id,team,reason,cause,created_at,released_at) VALUES('closed','a','warning','dispute',?,?)`, since.UnixNano(), since.UnixNano())
			}
			rewriteSchemaExec(t, s.db, `UPDATE credit_grants SET amount_micro=?,created_at=? WHERE team='a' AND id='fund'`, 5000*MicroCreditsPerCent, paid.UnixNano())
			rewriteSchemaExec(t, s.db, `UPDATE nodes SET execution_json=? WHERE team='a' AND run_id='run'`, []byte(`{"requires":{"set":true,"value":["sparkwing-64cpu"]}}`))
			indexFixtureUnit(t, s, "a", *demand.Target)
			table := CreditRateTable{{Cores: 64, MicroPerSecond: 10}}
			if _, err := s.AsOperator().SetCreditSettings(t.Context(), CreditSettingsUpdate{RateTable: &table}); err != nil {
				t.Fatal(err)
			}
			demand.Target, demand.Kinds = nil, []capability.UnitKind{capability.UnitNode}
			if claim := checkTimedAward(t, s, demand, now, due); claim.NodeID != "job" {
				t.Fatalf("claim: %+v", claim)
			}
		})
	}
}

func TestClaimWaitUsesBurstMonthBoundary(t *testing.T) {
	s, demand, now := meteredUnitFixture(t, true)
	due := time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	*now = due.Add(-2 * time.Minute)
	rewriteSchemaExec(t, s.db, `UPDATE triggers SET expires_at=? WHERE team='a' AND id='run'`, due.Add(time.Hour).UnixNano())
	owner := authorityMember(t, s, "owner", RoleOwner)
	policy := runspec.BurstPlacement{Preferences: []runspec.PlacementStep{{Target: "cloud"}}}
	body := sealWith(t, runspec.SealedRequest{Request: runspec.Request{Burst: &policy, Git: runspec.Git{Repository: runspec.Repository{Key: "gh:1", Display: "https://github.com/acme/repo"}}}}, assertedProvenance(t, "ci", "", ""))
	rewriteSchemaExec(t, s.db, `UPDATE runs SET request_json=?,created_principal='owner',created_subject_kind='account' WHERE team='a' AND id='run'`, body)
	fixtureRunWriter(t, s, "run", runspec.PrincipalWriter("account", "owner"))
	indexFixtureUnit(t, s, "a", *demand.Target)
	claim, _ := meteredUnitClaim(t, s, demand)
	if _, err := s.AsOperator().RenewUnit(t.Context(), claim.Award.CapabilityPrefix, false); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(10 * time.Second)
	if err := s.ReleaseUnit(t.Context(), claim, claim.Award.CapabilityPrefix); err != nil {
		t.Fatal(err)
	}
	minutes := int64(1)
	if err := (&Tenant{s: s, team: "a"}).SetOverflowLimit(t.Context(), owner.Authority, &minutes); err != nil {
		t.Fatal(err)
	}
	*now = due.Add(-2 * time.Second)
	rewriteSchemaExec(t, s.db, `UPDATE nodes SET ready_at=?,queue_started_at=? WHERE team='a' AND run_id='run' AND node_id='job'`, now.UnixNano(), now.UnixNano())
	demand.Target, demand.Kinds = nil, []capability.UnitKind{capability.UnitNode}
	if claim := checkTimedAward(t, s, demand, now, due); claim.NodeID != "job" {
		t.Fatalf("claim: %+v", claim)
	}
}
