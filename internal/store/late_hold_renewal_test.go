package store

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/pkg/match"
)

func TestLateHoldRenewalKeepsTheStop(t *testing.T) {
	CheckLateHoldRenewal(t, authorityStore(t))
}

func CheckLateHoldRenewal(t *testing.T, s *Store) {
	t.Helper()
	checkLateHoldRenewal(t, s, 0)
}

func TestLateHoldDrainCrossesMidBeat(t *testing.T) {
	for _, reads := range []int{12, 20, 28} {
		t.Run(strconv.Itoa(reads), func(t *testing.T) {
			checkLateHoldRenewal(t, authorityStore(t), reads)
		})
	}
}

func checkLateHoldRenewal(t *testing.T, s *Store, earlyReads int) {
	t.Helper()
	s, demand, now := meteredUnitFixtureStore(t, s, true)
	ctx := t.Context()
	claim, actor := meteredUnitClaim(t, s, demand)
	tenant := &Tenant{s: s, team: "a"}
	ref := runspec.NodeRef{RunID: "run", NodeID: "job"}
	admitExecution(t, tenant, actor)
	if _, err := tenant.TransitionNode(ctx, StartNode{Ref: ref, Actor: actor, SourceAttempt: sourceAttempt(0)}); err != nil {
		t.Fatal(err)
	}
	// safety: rounding billed compute up to a whole second lets the funded lease outlast the hold even at 60 seconds.
	*now = now.Add(1250 * time.Millisecond)
	beat, err := s.AsOperator().RenewUnit(ctx, claim.Award.CapabilityPrefix, true)
	if err != nil {
		t.Fatal(err)
	}
	*now = now.Add(125 * time.Millisecond)
	drain := now.Add(time.Minute)
	if _, err := tenant.TestOnlyHoldForDispute(ctx, "late-hold", "", "dispute", *now); err != nil {
		t.Fatal(err)
	}
	*now = drain.Add(125 * time.Millisecond)
	if !now.Before(beat.ExpiresAt) {
		t.Fatalf("test needs a live lease after the hold drain: expiry=%v drain=%v", beat.ExpiresAt, drain)
	}
	if earlyReads > 0 {
		clock := func() time.Time {
			if earlyReads > 0 {
				earlyReads--
				return drain.Add(-time.Millisecond)
			}
			return *now
		}
		s.clock, s.pinnedClock = clock, clock
	}
	if _, err := s.AsOperator().RenewUnit(ctx, claim.Award.CapabilityPrefix, true); err == nil {
		t.Fatal("renewal succeeded past the hold drain")
	} else if refusal, ok := errors.AsType[*ErrIllegalTransition](err); !ok || refusal.Reason != ReasonHolderRights {
		t.Fatalf("late renewal refused with %v; want holder rights refusal", err)
	}
	row, err := tenant.ReadNode(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	var reason string
	var persistedDrain *int64
	if err := s.db.QueryRowContext(ctx, `SELECT stop_reason,drain_deadline_at FROM billing_awards WHERE team='a'`).Scan(&reason, &persistedDrain); err != nil {
		t.Fatal(err)
	}
	if reason == "" || persistedDrain == nil || *persistedDrain != drain.UnixNano() || row.CancelRequestedAt == nil {
		t.Fatalf("late hold rolled back its stop: reason=%q, drain=%v, cancel_requested=%v", reason, persistedDrain, row.CancelRequestedAt)
	}
	if row.LeaseExpiresAt == nil || !row.LeaseExpiresAt.Equal(*now) {
		t.Fatalf("renewal expiry = %v; want %v", row.LeaseExpiresAt, *now)
	}
}

func TestLateHoldOwnerAndEvaluationKeepTheStop(t *testing.T) {
	t.Run("owner", func(t *testing.T) { CheckLateHoldOwner(t, authorityStore(t), true) })
	t.Run("unmetered owner", func(t *testing.T) { CheckLateHoldOwner(t, authorityStore(t), false) })
	t.Run("eval", func(t *testing.T) { CheckLateHoldEval(t, authorityStore(t)) })
}

func CheckLateHoldOwner(t *testing.T, s *Store, metered bool) {
	t.Helper()
	s, demand, now := meteredUnitFixtureStore(t, s, false)
	s.claimProfiles = claimProfileFake{profile: match.Profile{Labels: []string{"team-4cpu"}}}
	demand.Target = &UnitRef{Kind: capability.UnitTrigger, RunID: "run"}
	ctx := t.Context()
	owner, actor := meteredUnitClaim(t, s, demand)
	tenant := &Tenant{s: s, team: "a"}
	self, err := tenant.ReconcileNode(ctx, ReconcileRequest{Ref: runspec.NodeRef{RunID: "run", NodeID: "job"}, Actor: actor, Policy: runstate.SourceNone})
	if err != nil {
		t.Fatal(err)
	}
	principal, err := s.AsOperator().ResolveAuthority(ctx, capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: self.Claim.CapabilityPrefix})
	if err != nil {
		t.Fatal(err)
	}
	_, holder, err := renewalActor(principal.Capability)
	if err != nil {
		t.Fatal(err)
	}
	admitExecution(t, tenant, holder)
	if _, err := tenant.TransitionNode(ctx, StartNode{Ref: self.Node.Ref, Actor: holder, SourceAttempt: sourceAttempt(0)}); err != nil {
		t.Fatal(err)
	}
	awards := 2
	if !metered {
		s.testOnlyExec(t, `UPDATE billing_awards SET metered=0 WHERE team='a' AND unit_kind='trigger'`)
		awards = 1
	}
	checkLateOwnerOrEval(t, s, owner.Award.CapabilityPrefix, now, awards, metered, `SELECT lease_expires_at FROM triggers WHERE team=? AND id=?`)
}

func CheckLateHoldEval(t *testing.T, s *Store) {
	t.Helper()
	s, demand, now := meteredUnitFixtureStore(t, s, true)
	demand.Target = &UnitRef{Kind: capability.UnitEval, RunID: "run", NodeID: "job", SourceGeneration: 7}
	s.testOnlyExec(t, `UPDATE runs SET dispatch='controller'`)
	s.testOnlyExec(t, `UPDATE triggers SET unit_kind='plan'`)
	s.testOnlyExec(t, `UPDATE nodes SET status='done',outcome='success',finished_at=1,generation=7,expansion='expected'`)
	s.testOnlyExec(t, `INSERT INTO eval_units(team,run_id,source_node_id,source_generation,status) VALUES ('a','run','job',7,'pending')`)
	indexFixtureUnit(t, s, "a", *demand.Target)
	eval, _ := meteredUnitClaim(t, s, demand)
	checkLateOwnerOrEval(t, s, eval.Award.CapabilityPrefix, now, 1, true, `SELECT lease_expires_at FROM eval_units WHERE team=? AND run_id=?`)
}

func checkLateOwnerOrEval(t *testing.T, s *Store, prefix string, now *time.Time, awards int, clamp bool, leaseQuery string) {
	t.Helper()
	ctx := t.Context()
	tenant := &Tenant{s: s, team: "a"}
	if _, err := s.AsOperator().RenewUnit(ctx, prefix, true); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(1250 * time.Millisecond)
	beat, err := s.AsOperator().RenewUnit(ctx, prefix, true)
	if err != nil {
		t.Fatal(err)
	}
	*now = now.Add(125 * time.Millisecond)
	drain := now.Add(time.Minute)
	if _, err := tenant.TestOnlyHoldForDispute(ctx, "late-hold", "", "dispute", *now); err != nil {
		t.Fatal(err)
	}
	*now = drain.Add(125 * time.Millisecond)
	if !now.Before(beat.ExpiresAt) {
		t.Fatalf("fixture lease %v does not outlive drain %v", beat.ExpiresAt, drain)
	}
	if _, err := s.AsOperator().RenewUnit(ctx, prefix, true); err == nil {
		t.Fatal("renewal succeeded past the hold drain")
	} else if refusal, ok := errors.AsType[*ErrIllegalTransition](err); !ok || refusal.Reason != ReasonHolderRights {
		t.Fatalf("late renewal refused with %v; want holder rights refusal", err)
	}
	wantLease := beat.ExpiresAt
	if clamp {
		wantLease = *now
	}
	var lease int64
	if err := s.queryRow(ctx, leaseQuery, "a", "run").Scan(&lease); err != nil || lease != wantLease.UnixNano() {
		t.Fatalf("lease expiry = %v, %v; want %v", time.Unix(0, lease), err, wantLease)
	}
	var stopped int
	if err := s.queryRow(ctx, `SELECT COUNT(*) FROM billing_awards WHERE team=? AND stop_reason<>'' AND drain_deadline_at=?`, "a", drain.UnixNano()).Scan(&stopped); err != nil || stopped != awards {
		t.Fatalf("stopped awards = %d, %v; want %d", stopped, err, awards)
	}
}

func CheckLateHoldReapsAtRefusal(t *testing.T, s *Store) {
	t.Helper()
	s, demand, now := meteredUnitFixtureStore(t, s, true)
	ctx := t.Context()
	claim, actor := meteredUnitClaim(t, s, demand)
	tenant := &Tenant{s: s, team: "a"}
	ref := runspec.NodeRef{RunID: "run", NodeID: "job"}
	admitExecution(t, tenant, actor)
	if _, err := tenant.TransitionNode(ctx, StartNode{Ref: ref, Actor: actor, SourceAttempt: sourceAttempt(0)}); err != nil {
		t.Fatal(err)
	}
	start := *now
	beat, err := s.AsOperator().RenewUnit(ctx, claim.Award.CapabilityPrefix, true)
	if err != nil {
		t.Fatal(err)
	}
	s.testOnlyExec(t, `INSERT INTO concurrency_entries(team,key,capacity,updated_at) VALUES ('a','job:global:hold-test',1,1)`)
	s.testOnlyExec(t, `INSERT INTO concurrency_holders(team,key,holder_id,run_id,node_id,claimed_at,lease_expires_at,generation)
 VALUES ('a','job:global:hold-test','held','run','job',?,?,?)`, start.UnixNano(), beat.ExpiresAt.UnixNano(), actor.Generation)
	before := lateHoldEndpoints(t, s)
	*now = start.Add(time.Second)
	if _, err := tenant.TestOnlyHoldForDispute(ctx, "late-hold", "", "dispute", *now); err != nil {
		t.Fatal(err)
	}
	*now = start.Add(62 * time.Second)
	if _, err := s.AsOperator().RenewUnit(ctx, claim.Award.CapabilityPrefix, true); err == nil {
		t.Fatal("renewal succeeded past the hold drain")
	}
	if after := lateHoldEndpoints(t, s); after != before {
		t.Fatalf("late beat changed heartbeat or checkpoint: before %v, after %v", before, after)
	}
	var capacity int64
	if err := s.queryRow(ctx, `SELECT lease_expires_at FROM concurrency_holders WHERE team=? AND run_id=? AND node_id=?`, "a", "run", "job").Scan(&capacity); err != nil || capacity != now.UnixNano() {
		t.Fatalf("capacity expiry = %v, %v; want %v", time.Unix(0, capacity), err, *now)
	}
	reaped, err := s.AsOperator().ReapUnits(ctx, 10)
	if err != nil || len(reaped) != 1 || !reaped[0].Cancelled {
		t.Fatalf("reap after the hold drain: %+v, %v", reaped, err)
	}
	// safety: settlement includes the second the job ran between drain and refusal.
	unitBillingTotal(t, s, 620, true)
}

func lateHoldEndpoints(t *testing.T, s *Store) [2]int64 {
	t.Helper()
	var result [2]int64
	if err := s.queryRow(t.Context(), `SELECT last_heartbeat, MAX(charged_through)
 FROM nodes JOIN billable_intervals USING (team,run_id,node_id,generation)
 WHERE team=? AND run_id=? AND node_id=? GROUP BY last_heartbeat`, "a", "run", "job").Scan(&result[0], &result[1]); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestLateHoldReapsAfterComputeTransition(t *testing.T) {
	for _, mode := range []string{"start", "retry", "clock behind"} {
		t.Run(mode, func(t *testing.T) { CheckLateHoldReapsAfterComputeTransition(t, authorityStore(t), mode) })
	}
}

func CheckLateHoldReapsAfterComputeTransition(t *testing.T, s *Store, mode string) {
	t.Helper()
	s, demand, now := meteredUnitFixtureStore(t, s, true)
	ctx := t.Context()
	s.testOnlyExec(t, `UPDATE nodes SET execution_json=?`, []byte(`{"requires":{"set":true,"value":["sparkwing-4cpu"]},"retry":{"set":true,"value":1}}`))
	claim, actor := meteredUnitClaim(t, s, demand)
	tenant := &Tenant{s: s, team: "a"}
	ref := runspec.NodeRef{RunID: "run", NodeID: "job"}
	admitExecution(t, tenant, actor)
	start := StartNode{Ref: ref, Actor: actor, SourceAttempt: sourceAttempt(0)}
	holdAt, expiry := now.Add(-time.Second), claim.Award.LeaseExpiresAt
	if mode == "retry" {
		if _, err := tenant.TransitionNode(ctx, start); err != nil {
			t.Fatal(err)
		}
		*now = now.Add(1250 * time.Millisecond)
		beat, err := s.AsOperator().RenewUnit(ctx, claim.Award.CapabilityPrefix, true)
		if err != nil {
			t.Fatal(err)
		}
		holdAt, expiry = now.Add(125*time.Millisecond), beat.ExpiresAt
		*now = holdAt
	}
	if _, err := tenant.TestOnlyHoldForDispute(ctx, "late-hold", "", "dispute", holdAt); err != nil {
		t.Fatal(err)
	}
	drain := holdAt.Add(time.Minute)
	*now = drain.Add(50 * time.Millisecond)
	if !now.Before(expiry) {
		t.Fatalf("fixture lease %v does not outlive %v", expiry, *now)
	}
	if mode == "retry" {
		retry := RetryNode{Ref: ref, Actor: actor, SourceAttempt: sourceAttempt(1), Result: &runstate.NodeResult{Outcome: runstate.NodeFailed, Reason: "verify"}}
		if applied, err := tenant.TransitionNode(ctx, retry); err != nil || applied.Attempt != 2 {
			t.Fatalf("retry before late beat: %+v, %v", applied, err)
		}
	} else if _, err := tenant.TransitionNode(ctx, start); err != nil {
		t.Fatal(err)
	}
	committed := *now
	*now = drain.Add(125 * time.Millisecond)
	if mode == "clock behind" {
		// safety: an already-open controller has no process-local clock floor from this interval.
		*now = drain.Add(time.Millisecond)
		s.clockFloor.Store(now.UnixNano())
	}
	if _, err := s.AsOperator().RenewUnit(ctx, claim.Award.CapabilityPrefix, true); err == nil {
		t.Fatal("late renewal succeeded")
	}
	if mode == "clock behind" {
		*now = committed
	}
	reaped, err := s.AsOperator().ReapUnits(ctx, 10)
	if err != nil || len(reaped) != 1 || !reaped[0].Cancelled {
		t.Fatalf("reap after late hold: %+v, %v", reaped, err)
	}
	var unsettled int
	if err := s.queryRow(ctx, `SELECT COUNT(*) FROM billing_awards WHERE team=? AND settled_at IS NULL`, "a").Scan(&unsettled); err != nil || unsettled != 0 {
		t.Fatalf("unsettled awards = %d, %v", unsettled, err)
	}
}
