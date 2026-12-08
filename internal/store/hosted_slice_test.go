package store

import (
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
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
		want := min(tc.want, 60)
		if got, err := configuredHostedSlice(DialectSQLite); got != want || (err != nil) != (want == 0) {
			t.Errorf("SQLite setting %q: got %d, %v; want %d", tc.value, got, err, want)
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
	*now = now.Add(2 * time.Second)
	s.testOnlyExec(t, `UPDATE nodes SET ready_at=?`, now.UnixNano())
	replacement, _ := meteredUnitClaim(t, s, demand)
	if replacement.Award.Generation <= claim.Award.Generation {
		t.Fatal("requeue reused the settled generation")
	}
	unitBillingTotal(t, s, 600+wantSlice*10, false)
	if err := s.ReleaseUnit(ctx, replacement, replacement.Award.CapabilityPrefix); err != nil {
		t.Fatal(err)
	}
	unitBillingTotal(t, s, 600, true)
}

func TestSQLiteIgnoresHostedSlice(t *testing.T) {
	t.Setenv(hostedSliceEnv, "180")
	CheckHostedSliceBilling(t, authorityStore(t), 60)
}

func TestHostedSliceExcludesOtherAwards(t *testing.T) {
	s, _ := unitClaimFixture(t)
	for _, tc := range []struct {
		name     string
		dialect  Dialect
		unit     capability.UnitKind
		executor string
		metered  bool
		start    capability.BillingStart
		want     bool
	}{
		{"eligible", DialectPostgres, capability.UnitNode, TierCloud, true, capability.BillingAtStart, true},
		{"plan", DialectPostgres, capability.UnitPlan, TierCloud, true, capability.BillingAtStart, false},
		{"trigger", DialectPostgres, capability.UnitTrigger, TierCloud, true, capability.BillingAtStart, false},
		{"eval", DialectPostgres, capability.UnitEval, TierCloud, true, capability.BillingAtStart, false},
		{"customer", DialectPostgres, capability.UnitNode, "customer", true, capability.BillingAtStart, false},
		{"unmetered", DialectPostgres, capability.UnitNode, TierCloud, false, capability.BillingAtStart, false},
		{"award time", DialectPostgres, capability.UnitNode, TierCloud, true, capability.BillingAtAward, false},
		{"sqlite", DialectSQLite, capability.UnitNode, TierCloud, true, capability.BillingAtStart, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			err := s.inTx(ctx, func(tx *storeTx) error {
				dialect := tx.dialect
				tx.dialect = tc.dialect
				billing := capability.BillingProvenance{Metered: tc.metered, ExecutorClass: tc.executor, Start: tc.start}
				got, err := hostedSliceAwardTx(ctx, tx, "a", "run", tc.unit, &billing)
				if got != tc.want || err != nil {
					t.Errorf("eligible = %v, %v; want %v", got, err, tc.want)
				}
				tx.dialect = dialect
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
		})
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

func CheckHostedSlicePreparation(t *testing.T, s *Store) {
	t.Helper()
	s, demand, now := meteredUnitFixtureStore(t, s, true)
	ctx := t.Context()
	claim, err := s.AsOperator().ClaimUnit(ctx, demand)
	if err != nil {
		t.Fatal(err)
	}
	if want := now.Add(time.Minute); !claim.Award.LeaseExpiresAt.Equal(want) {
		t.Fatalf("bootstrap expiry=%v; want %v", claim.Award.LeaseExpiresAt, want)
	}
	root, fence := launcherMeteredFence(t, s, demand, claim, capability.UnitNode)
	// safety: disabling the option while the initial reservation is outstanding must not extend preparation.
	s.hostedSliceSeconds = SliceSeconds
	*now = now.Add(30 * time.Second)
	prepared, err := s.renewLauncherPreparation(ctx, root, []capability.LeaseRef{fence})
	if want := now.Add(time.Minute); err != nil || len(prepared) != 1 || !prepared[0].ExpiresAt.Equal(want) {
		t.Fatalf("launcher preparation=%+v, %v; want expiry %v", prepared, err, want)
	}
	unitBillingTotal(t, s, 1800, false)
	operator := authorityMember(t, s, "operator", RoleOwner)
	operator.Kind = runstate.ActorOperator
	tenant := &Tenant{s: s, team: "a"}
	if _, err := tenant.TransitionRun(ctx, runstate.RunTransition{RunID: "run", To: runstate.RunCancelled, Cause: runstate.RunCancel, Actor: operator, Reason: "user_cancelled"}); err != nil {
		t.Fatal(err)
	}
	unitBillingTotal(t, s, 0, true)
}

func CheckHostedSliceRetry(t *testing.T, s *Store) {
	t.Helper()
	s, demand, now := meteredUnitFixtureStore(t, s, true)
	ctx := t.Context()
	s.testOnlyExec(t, `UPDATE nodes SET execution_json=?`, []byte(`{"requires":{"set":true,"value":["sparkwing-4cpu"]},"retry":{"set":true,"value":1}}`))
	_, actor := meteredUnitClaim(t, s, demand)
	tenant := &Tenant{s: s, team: "a"}
	admitExecution(t, tenant, actor)
	ref := runspec.NodeRef{RunID: "run", NodeID: "job"}
	if _, err := tenant.TransitionNode(ctx, StartNode{Ref: ref, Actor: actor, SourceAttempt: sourceAttempt(0)}); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(2 * time.Second)
	retry := RetryNode{Ref: ref, Actor: actor, SourceAttempt: sourceAttempt(1), Result: &runstate.NodeResult{Outcome: runstate.NodeFailed, Reason: "verify", MaskedError: "try again"}}
	if applied, err := tenant.TransitionNode(ctx, retry); err != nil || applied.Attempt != 2 {
		t.Fatalf("retry: %+v, %v", applied, err)
	}
	unitBillingTotal(t, s, 1800, false)
	*now = now.Add(3 * time.Second)
	if _, err := tenant.TransitionNode(ctx, ReportNode{Ref: ref, Actor: actor, SourceAttempt: sourceAttempt(2), Outcome: runstate.NodeSuccess}); err != nil {
		t.Fatal(err)
	}
	unitBillingTotal(t, s, 600, true)
	rewriteSchemaCount(t, s.db, "billing_awards", 1)
	rewriteSchemaCount(t, s.db, "billable_intervals", 2)
}

func CheckHostedSliceFallback(t *testing.T, s *Store) {
	t.Helper()
	s, demand, now := meteredUnitFixtureStore(t, s, true)
	ctx := t.Context()
	rewriteSchemaExec(t, s.db, `UPDATE credit_grants SET amount_micro=600`)
	demand.Target = nil
	demand.Kinds = []capability.UnitKind{capability.UnitNode}
	claim, _ := meteredUnitClaim(t, s, demand)
	unitBillingTotal(t, s, 600, false)
	start := *now
	for _, step := range []struct {
		elapsed, funds, wantLease, wantDebit int64
	}{
		{0, 600, 60, 600},
		{20, 800, 60, 800},
		{40, 10000, 180, 2200},
		{100, 2200, 60, 2200},
		{120, 10000, 180, 3000},
	} {
		rewriteSchemaExec(t, s.db, rewritePh(s.dialect, `UPDATE credit_grants SET amount_micro=?`), step.funds)
		*now = start.Add(time.Duration(step.elapsed) * time.Second)
		beat, err := s.AsOperator().RenewUnit(ctx, claim.Award.CapabilityPrefix, false)
		if want := now.Add(time.Duration(step.wantLease) * time.Second); err != nil || beat.CancelRequested || !beat.ExpiresAt.Equal(want) {
			t.Fatalf("funds=%d: beat=%+v, %v; want expiry %v", step.funds, beat, err, want)
		}
		unitBillingTotal(t, s, step.wantDebit, false)
	}
}

func CheckHostedSliceOverflowFixed(t *testing.T, s *Store, perRun bool) {
	t.Helper()
	s, demand, now := meteredUnitFixtureStore(t, s, true)
	ctx := t.Context()
	tenant := &Tenant{s: s, team: "a"}
	owner := authorityMember(t, s, "owner", RoleOwner)
	policy := runspec.BurstPlacement{Preferences: []runspec.PlacementStep{{Target: "cloud"}}}
	if perRun {
		policy.OverflowMinutes = new(int64(2))
	}
	req := runspec.SealedRequest{Request: runspec.Request{Burst: &policy, Git: runspec.Git{
		Repository: runspec.Repository{Key: "gh:1", Display: "https://github.com/acme/repo"},
	}}}
	body := sealWith(t, req, assertedProvenance(t, "ci", "", ""))
	s.testOnlyExec(t, `UPDATE runs SET request_json=?,created_principal='owner',created_subject_kind='account'`, body)
	fixtureRunWriter(t, s, "run", runspec.PrincipalWriter("account", "owner"))
	indexFixtureUnit(t, s, "a", *demand.Target)
	if err := tenant.SetOverflowLimit(ctx, owner.Authority, new(int64(10))); err != nil {
		t.Fatal(err)
	}
	claim, _ := meteredUnitClaim(t, s, demand)
	unitBillingTotal(t, s, 600, false)
	if err := tenant.SetOverflowLimit(ctx, owner.Authority, new(int64(2))); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		wantLease, wantPaid int64
	}{{60, 600}, {60, 800}} {
		beat, err := s.AsOperator().RenewUnit(ctx, claim.Award.CapabilityPrefix, false)
		if want := now.Add(time.Duration(tc.wantLease) * time.Second); err != nil || beat.CancelRequested || !beat.ExpiresAt.Equal(want) {
			t.Fatalf("overflow renewal: beat=%+v, %v; want expiry %v", beat, err, want)
		}
		unitBillingTotal(t, s, tc.wantPaid, false)
		*now = now.Add(20 * time.Second)
	}
	if err := tenant.SetOverflowLimit(ctx, owner.Authority, new(int64(10))); err != nil {
		t.Fatal(err)
	}
	const lease, paid = 60, 1000
	beat, err := s.AsOperator().RenewUnit(ctx, claim.Award.CapabilityPrefix, false)
	if want := now.Add(time.Duration(lease) * time.Second); err != nil || beat.CancelRequested || !beat.ExpiresAt.Equal(want) {
		t.Fatalf("raised saved limit: beat=%+v, %v; want expiry %v", beat, err, want)
	}
	unitBillingTotal(t, s, paid, false)
}

func CheckHostedSliceAboveLeaseCap(t *testing.T, s *Store) {
	t.Helper()
	s.hostedSliceSeconds = 240
	s, demand, now := meteredUnitFixtureStore(t, s, true)
	claim, _ := meteredUnitClaim(t, s, demand)
	unitBillingTotal(t, s, 2400, false)
	beat, err := s.AsOperator().RenewUnit(t.Context(), claim.Award.CapabilityPrefix, false)
	if want := now.Add(3 * time.Minute); err != nil || !beat.ExpiresAt.Equal(want) {
		t.Fatalf("prepayment larger than the lease cap: beat=%+v, %v; want expiry %v", beat, err, want)
	}
}

func CheckHostedSliceRequiresDirectProvenance(t *testing.T, s *Store, mode string, wait time.Duration, paid int64) {
	t.Helper()
	s, demand, now := meteredUnitFixtureStore(t, s, true)
	ctx := t.Context()
	_, actor := meteredUnitClaim(t, s, demand)
	tenant := &Tenant{s: s, team: "a"}
	ref := runspec.NodeRef{RunID: "run", NodeID: "job"}
	admitExecution(t, tenant, actor)
	if _, err := tenant.TransitionNode(ctx, StartNode{Ref: ref, Actor: actor, SourceAttempt: sourceAttempt(0)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AsOperator().RenewUnit(ctx, actor.CapabilityPrefix, true); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(wait)
	var beat runstate.LeaseBeat
	var err error
	if mode == "tenant" {
		beat, err = tenant.RenewNodeClaim(ctx, ref, actor)
	} else {
		principal, resolveErr := s.AsOperator().ResolveAuthority(ctx, actor.Authority)
		if resolveErr != nil {
			t.Fatal(resolveErr)
		}
		provenance := *principal.Capability.Billing
		if mode == "at award" {
			provenance.Start = capability.BillingAtAward
			s.testOnlyExec(t, `UPDATE billing_awards SET billing_start=? WHERE team=? AND reservation_id=?`, provenance.Start, "a", provenance.ReservationID)
		} else {
			provenance.ReservationID += "-mismatch"
		}
		err = s.inUnitRenewalTx(ctx, func(tx *storeTx) error {
			if err := lockActorTx(ctx, tx, actor); err != nil {
				return err
			}
			return tenant.renewNodeClaimTx(ctx, tx, ref, actor, &beat, &provenance)
		})
	}
	if err != nil || !beat.ExpiresAt.Equal(now.Add(time.Minute)) {
		t.Fatalf("renewal = %+v, %v; want a 60-second lease", beat, err)
	}
	unitBillingTotal(t, s, paid, false)
}
