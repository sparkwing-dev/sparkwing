package store

import (
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

func TestHostedSliceConfiguration(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  int64
	}{{"", 60}, {"60", 60}, {"120", 120}, {"180", 180}, {"90", 0}} {
		t.Setenv(hostedSliceEnv, tc.value)
		got, err := configuredHostedSlice(DialectPostgres)
		if got != tc.want || (err != nil) != (tc.want == 0) {
			t.Errorf("PostgreSQL setting %q: got %d, %v; want %d", tc.value, got, err, tc.want)
		}
		if got, err := configuredHostedSlice(DialectSQLite); got != 60 || err != nil {
			t.Errorf("SQLite setting %q: got %d, %v; want 60", tc.value, got, err)
		}
	}
}

func CheckHostedSliceBilling(t *testing.T, s *Store, wantSlice int64) {
	t.Helper()
	s, demand, now := meteredUnitFixtureStore(t, s, true)
	ctx := t.Context()
	state, err := (&Tenant{s: s, team: "a"}).CreditState(ctx, 0)
	if err != nil || state.HostedJobSliceSeconds != wantSlice {
		t.Fatalf("reported slice=%d, %v; want %d", state.HostedJobSliceSeconds, err, wantSlice)
	}
	if wantSlice > 60 {
		rewriteSchemaExec(t, s.db, `UPDATE credit_grants SET amount_micro=600`)
		if claim, err := s.AsOperator().ClaimUnit(ctx, demand); err == nil || len(claim.Bearer) != 0 {
			t.Fatal("admitted work that could only fund the default slice")
		}
		unitBillingTotal(t, s, 0, true)
		rewriteSchemaExec(t, s.db, `UPDATE credit_grants SET amount_micro=1000000`)
	}
	claim, _ := meteredUnitClaim(t, s, demand)
	unitBillingTotal(t, s, wantSlice*10, false)
	for _, elapsed := range []int64{0, 21} {
		*now = now.Add(time.Duration(elapsed) * time.Second)
		beat, err := s.AsOperator().RenewUnit(ctx, claim.Award.CapabilityPrefix, false)
		if want := now.Add(time.Duration(wantSlice) * time.Second); err != nil || !beat.ExpiresAt.Equal(want) {
			t.Fatalf("expiry=%v, %v; want %v", beat.ExpiresAt, err, want)
		}
		unitBillingTotal(t, s, (wantSlice+elapsed)*10, false)
	}
	if err := s.ReleaseUnit(ctx, claim, claim.Award.CapabilityPrefix); err != nil {
		t.Fatal(err)
	}
	unitBillingTotal(t, s, 600, true)
}

func TestSQLiteIgnoresHostedSlice(t *testing.T) {
	t.Setenv(hostedSliceEnv, "180")
	CheckHostedSliceBilling(t, authorityStore(t), 60)
}

func TestHostedSliceExcludesOtherAwards(t *testing.T) {
	s := &Store{dialect: DialectPostgres, hostedSliceSeconds: 180}
	for _, unit := range []capability.UnitKind{capability.UnitPlan, capability.UnitTrigger, capability.UnitEval} {
		if got := s.reservationSeconds(unit, true); got != 60 {
			t.Errorf("Cloud %s reservation = %d, want 60", unit, got)
		}
	}
	if got := s.reservationSeconds(capability.UnitNode, false); got != 60 {
		t.Errorf("customer-hosted reservation = %d, want 60", got)
	}
}

func CheckHostedSliceReap(t *testing.T, s *Store, wantSlice int64) {
	t.Helper()
	s, demand, now := meteredUnitFixtureStore(t, s, true)
	ctx := t.Context()
	start := *now
	claim, actor := meteredUnitClaim(t, s, demand)
	tenant := &Tenant{s: s, team: "a"}
	admitExecution(t, tenant, actor)
	ref := runspec.NodeRef{RunID: "run", NodeID: "job"}
	if _, err := tenant.TransitionNode(ctx, StartNode{Ref: ref, Actor: actor, SourceAttempt: sourceAttempt(0)}); err != nil {
		t.Fatal(err)
	}
	beat, err := s.AsOperator().RenewUnit(ctx, claim.Award.CapabilityPrefix, true)
	if want := start.Add(time.Duration(wantSlice) * time.Second); err != nil || !beat.ExpiresAt.Equal(want) {
		t.Fatalf("expiry=%v, %v; want %v", beat.ExpiresAt, err, want)
	}
	// safety: exercise the longest detection delay by putting the previous tick just before expiry.
	*now = beat.ExpiresAt.Add(-time.Nanosecond)
	if reaped, err := s.AsOperator().ReapUnits(ctx, 10); err != nil || len(reaped) != 0 {
		t.Fatalf("reaped before lease expiry: %v, %v", reaped, err)
	}
	*now = now.Add(10 * time.Second)
	if reaped, err := s.AsOperator().ReapUnits(ctx, 10); err != nil || len(reaped) != 1 {
		t.Fatalf("reap after %v: %v, %v", now.Sub(start), reaped, err)
	}
	t.Logf("dead host reaped %v after its last beat", now.Sub(start))
	unitBillingTotal(t, s, wantSlice*10, true)
}
