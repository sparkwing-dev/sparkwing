package store_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/secrets"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"

	_ "github.com/jackc/pgx/v5/stdlib"
)

func tracedPlanStore(tb testing.TB, dialect string, trace *store.StatementTrace, extra ...store.Option) *store.Store {
	tb.Helper()
	cipher, err := secrets.NewCipher(make([]byte, secrets.KeySize))
	if err != nil {
		tb.Fatal(err)
	}
	opts := []store.Option{
		store.WithPolicies(func(*store.Store) (store.Policies, error) {
			return store.Policies{Intake: storetest.IntakePolicy{}, SessionKeys: cipher, RunEnvironment: cipher}, nil
		}),
		store.WithPolicies(sealStorePolicies),
	}
	opts = append(opts, extra...)
	var s *store.Store
	switch dialect {
	case "sqlite":
		s = store.OpenTracedSQLiteForTest(tb, filepath.Join(tb.TempDir(), "state.db"), trace, opts...)
	case "controller":
		s = store.OpenTracedControllerPostgresForTest(tb, freshPostgresDatabase(tb), trace, opts...)
	default:
		s = store.OpenTracedPostgresForTest(tb, freshPostgresDatabase(tb), trace, opts...)
	}
	if _, err := s.DB().ExecContext(tb.Context(), storetest.Rebind(s, `INSERT INTO settings(key,value) VALUES ('payment_mode',?) ON CONFLICT(key) DO NOTHING`), []byte(`"test"`)); err != nil {
		tb.Fatal(err)
	}
	return s
}

func TestPostgresControllerPlanClockRoundTrips(t *testing.T) {
	storetest.PostgresURL(t)
	trace := &store.StatementTrace{}
	s := tracedPlanStore(t, "controller", trace)
	_, runID := tracePlanAcceptance(t, s, trace, 1000)
	var ready int
	if err := s.DB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM nodes WHERE run_id=$1 AND ready_at IS NOT NULL`, runID).Scan(&ready); err != nil || ready != 1000 {
		t.Fatalf("accepted plan released %d jobs, want 1,000: %v", ready, err)
	}
	totals := trace.Take()
	t.Logf("%d standalone clock reads in %d statements", totals.ClockReads, totals.Statements)
	if totals.ClockReads > 14_100 {
		t.Fatalf("1,000-job plan exceeded the budget of 14,100 standalone clock reads")
	}
}

func tracePlanAcceptance(t *testing.T, s *store.Store, trace *store.StatementTrace, jobs int) (*store.Tenant, string) {
	t.Helper()
	tenant, request, err := storePlanSealRequestFor(t.Context(), s, "clock-plan", false, func(input *store.IntakeRequest, doc *nodewire.PlanDoc) {
		input.Request.Dispatch = runspec.DispatchController
		doc.Jobs = planOfLeaves(jobs)
		for i := range doc.Jobs {
			doc.Jobs[i].Needs = nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	trace.Enabled.Store(true)
	if _, err := tenant.AcceptPlan(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	trace.Enabled.Store(false)
	return tenant, request.RunID
}

// perf: step runs after each request of one hosted job so a caller can take that request's statement counts.
func traceJobLifecycle(t *testing.T, trace *store.StatementTrace, jobs, renewals int, step func(string, *store.Store)) {
	t.Helper()
	s := tracedPlanStore(t, "controller", trace)
	tenant, runID := tracePlanAcceptance(t, s, trace, jobs)
	trace.Take()
	ctx := t.Context()
	operator, err := acceptanceBootstrap(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	operatorRef := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: operator.Capability.Prefix}
	launcher, err := s.AsOperator().ProvisionCapability(ctx, capability.ProvisionSpec{
		Kind: capability.ProvisionService, Authority: &operatorRef, RegistrationID: "service:clock-launcher", Subject: capability.Subject{Kind: capability.SubjectService, ID: "clock-launcher"},
		Binding: capability.Binding{Kind: capability.BindingNone}, Grants: []capability.Grant{capability.ClaimsLaunch}, Metered: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ref := runspec.NodeRef{RunID: runspec.RunID(runID), NodeID: "barrier"}
	trace.Enabled.Store(true)
	claim, err := s.AsOperator().ClaimUnit(ctx, store.UnitDemand{CapabilityPrefix: launcher.Capability.Prefix, Target: &store.UnitRef{Kind: capability.UnitNode, RunID: ref.RunID, NodeID: ref.NodeID}})
	if err != nil {
		t.Fatal(err)
	}
	step("claim", s)
	issued, err := s.AsOperator().ExchangeCapability(ctx, capability.ExchangeSpec{BootstrapPrefix: claim.Award.CapabilityPrefix})
	if err != nil {
		t.Fatal(err)
	}
	step("exchange", s)
	prefix := issued.Capability.Prefix
	lookup := capability.CredentialLookup{Class: capability.CredentialBearer, Audience: capability.Controller, Digest: issued.Capability.Digest}
	auth, err := s.AsOperator().ReadAuthentication(ctx, lookup, capability.RequestEvidence{})
	if err != nil || len(auth.Authorities) == 0 || auth.Authorities[0].Principal.Capability.Prefix != prefix {
		t.Fatalf("authenticate exchanged claim: %v", err)
	}
	actor := runstate.Actor{
		Kind: runstate.ActorHolder, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: prefix}, CapabilityPrefix: prefix,
		NodeFence: runspec.NodeFence{RunID: ref.RunID, NodeID: ref.NodeID, Holder: claim.Award.Holder, Generation: claim.Award.Generation},
	}
	binding := runstate.CapacityBinding{RunID: runID, NodeID: string(ref.NodeID), Generation: int64(actor.Generation)}
	if admitted, err := tenant.MayStart(ctx, binding, actor); err != nil || admitted.Kind != runstate.AcquireGranted {
		t.Fatalf("admit job: %+v, %v", admitted, err)
	}
	step("capacity", s)
	started, err := tenant.TransitionNode(ctx, store.StartNode{Ref: ref, Actor: actor, SourceAttempt: new(runspec.AttemptOrdinal(0))})
	if err != nil {
		t.Fatal(err)
	}
	step("start", s)
	for range renewals {
		if _, err := s.AsOperator().RenewUnit(ctx, prefix, true); err != nil {
			t.Fatal(err)
		}
		step("renewal", s)
	}
	if _, err := tenant.TransitionNode(ctx, store.ReportNode{Ref: ref, Actor: actor, SourceAttempt: &started.Attempt, Outcome: runstate.NodeSuccess, Result: &runstate.NodeResult{Outcome: runstate.NodeSuccess}}); err != nil {
		t.Fatal(err)
	}
	step("completion", s)
	trace.Enabled.Store(false)
	run, err := tenant.ReadRun(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if jobs == 1 && (run.State != runstate.RunSuccess || run.FinishedAt == nil) {
		t.Fatalf("last job did not settle the run: state=%s finished=%v", run.State, run.FinishedAt)
	}
	if jobs > 1 && run.FinishedAt != nil {
		t.Fatal("reported a terminal run with other jobs awaiting execution")
	}
}

func TestPostgresJobLifecycleClockRoundTrips(t *testing.T) {
	storetest.PostgresURL(t)
	trace := &store.StatementTrace{}
	var totals store.StatementTraceTotals
	traceJobLifecycle(t, trace, 1, 1, func(string, *store.Store) {
		step := trace.Take()
		totals.Statements += step.Statements
		totals.ClockReads += step.ClockReads
		totals.WideRunReads += step.WideRunReads
		totals.BearerPrefixReads += step.BearerPrefixReads
		totals.QuotaExpirySweeps += step.QuotaExpirySweeps
		totals.SplitAdmissionReads += step.SplitAdmissionReads
	})
	t.Logf("%d standalone clock reads in %d statements", totals.ClockReads, totals.Statements)
	if totals.ClockReads > 200 {
		t.Fatalf("job lifecycle exceeded the budget of 200 standalone clock reads")
	}
	if totals.WideRunReads != 0 {
		t.Fatalf("job lifecycle read full job rows for a run %d times, want zero", totals.WideRunReads)
	}
	if totals.BearerPrefixReads != 0 {
		t.Fatalf("job lifecycle issued %d standalone bearer-prefix lookups", totals.BearerPrefixReads)
	}
	if totals.QuotaExpirySweeps != 0 || totals.SplitAdmissionReads != 0 {
		t.Fatalf("job lifecycle issued %d empty quota sweeps and %d split reservation reads", totals.QuotaExpirySweeps, totals.SplitAdmissionReads)
	}
}

// A write transaction verifies each credential chain under its locks once and keeps it across writes that cannot
// change authority, so each request reads the job and launcher credentials a fixed number of times.
func TestPostgresJobLifecycleReusesLockedAuthority(t *testing.T) {
	storetest.PostgresURL(t)
	trace := &store.StatementTrace{}
	want := map[string]struct{ authority, clocks int64 }{
		"claim": {11, 51}, "exchange": {11, 6}, "capacity": {6, 18}, "start": {4, 30}, "renewal": {7, 17}, "completion": {4, 41},
	}
	traceJobLifecycle(t, trace, 1, 2, func(request string, _ *store.Store) {
		got := trace.Take()
		if request == "capacity" && got.Statements > 68 {
			t.Errorf("capacity used %d statements, want at most 68", got.Statements)
		}
		if request == "renewal" && got.Statements > 77 {
			t.Errorf("renewal used %d statements, want at most 77", got.Statements)
		}
		if request == "exchange" && got.Statements > 33 {
			t.Errorf("exchange used %d statements, want at most 33", got.Statements)
		}
		if request == "start" && got.Statements > 99 {
			t.Errorf("start used %d statements, want at most 99", got.Statements)
		}
		if request == "claim" && got.Statements > 192 {
			t.Errorf("claim used %d statements, want at most 192", got.Statements)
		}
		if request == "renewal" && got.LedgerLocks != 1 {
			t.Errorf("heartbeat acquired the ledger lock %d times, want one", got.LedgerLocks)
		}
		t.Logf("%s: %d statements, %d credential reads, %d clock reads", request, got.Statements, got.AuthorityReads, got.ClockReads)
		if w := want[request]; got.AuthorityReads != w.authority || got.ClockReads > w.clocks {
			t.Errorf("%s read credentials %d times and the clock %d times, want %d and at most %d", request, got.AuthorityReads, got.ClockReads, w.authority, w.clocks)
		}
	})
}

func planOfLeaves(jobs int) []nodewire.JobSpec {
	cores, gateCores := 1.0, 0.25
	timeout, gateTimeout := int64(120000), int64(1800000)
	plan := []nodewire.JobSpec{{ID: "barrier", Steps: []nodewire.StepSpec{{ID: "body"}}, Cores: &gateCores, TimeoutMS: &gateTimeout}}
	for i := range jobs - 1 {
		plan = append(plan, nodewire.JobSpec{ID: fmt.Sprintf("leaf-%04d", i), Needs: []string{"barrier"}, Steps: []nodewire.StepSpec{{ID: "body"}}, Cores: &cores, TimeoutMS: &timeout})
	}
	return plan
}

func TestPlanAcceptanceStatementsStayFlatAsJobsGrow(t *testing.T) {
	for _, dialect := range []string{"sqlite", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			if dialect == "postgres" && os.Getenv(storetest.URLEnv) == "" {
				t.Skip(storetest.URLEnv + " not set")
			}
			trace := &store.StatementTrace{}
			s := tracedPlanStore(t, dialect, trace)
			now := time.Now().UTC()
			s.SetTestClock(t, func() time.Time { return now })
			accept := func(identity string, jobs int) store.StatementTraceTotals {
				t.Helper()
				tenant, request, err := storePlanSealRequestFor(t.Context(), s, identity, false, func(_ *store.IntakeRequest, doc *nodewire.PlanDoc) {
					doc.Jobs = planOfLeaves(jobs)
				})
				if err != nil {
					t.Fatal(err)
				}
				trace.Take()
				trace.Enabled.Store(true)
				defer trace.Enabled.Store(false)
				if _, err := tenant.AcceptPlan(t.Context(), request); err != nil {
					t.Fatal(err)
				}
				return trace.Take()
			}
			small, large := accept("small", 40), accept("large", 600)
			if large.Transactions != small.Transactions {
				t.Fatalf("transactions: %d for 40 jobs, %d for 600", small.Transactions, large.Transactions)
			}
			if extra := large.Statements - small.Statements; extra > 16 {
				t.Fatalf("560 more jobs cost %d more statements (%d against %d)", extra, large.Statements, small.Statements)
			}
			if extra := large.RowsWritten - small.RowsWritten; extra != 560 {
				t.Fatalf("560 more jobs wrote %d more rows", extra)
			}
		})
	}
}

func BenchmarkAcceptPlan(b *testing.B) {
	for _, dialect := range []string{"sqlite", "postgres"} {
		for _, jobs := range []int{150, 812, 5000} {
			b.Run(fmt.Sprintf("%s/jobs=%d", dialect, jobs), func(b *testing.B) {
				if dialect == "postgres" && os.Getenv(storetest.URLEnv) == "" {
					b.Skip(storetest.URLEnv + " not set")
				}
				trace := &store.StatementTrace{}
				s := tracedPlanStore(b, dialect, trace)
				now := time.Now().UTC()
				s.SetTestClock(b, func() time.Time { return now })
				var statements, rows int64
				var held time.Duration
				iteration := 0
				for b.Loop() {
					b.StopTimer()
					iteration++
					tenant, request, err := storePlanSealRequestFor(b.Context(), s, fmt.Sprintf("bench%d", iteration), false, func(_ *store.IntakeRequest, doc *nodewire.PlanDoc) {
						doc.Jobs = planOfLeaves(jobs)
					})
					if err != nil {
						b.Fatal(err)
					}
					trace.Take()
					trace.Enabled.Store(true)
					b.StartTimer()
					if _, err := tenant.AcceptPlan(b.Context(), request); err != nil {
						b.Fatal(err)
					}
					b.StopTimer()
					trace.Enabled.Store(false)
					totals := trace.Take()
					statements += totals.Statements
					rows += totals.RowsWritten
					held += totals.Held
					b.StartTimer()
				}
				n := float64(iteration)
				b.ReportMetric(float64(statements)/n, "statements/op")
				b.ReportMetric(float64(rows)/n, "rows_written/op")
				b.ReportMetric(float64(held.Milliseconds())/n, "write_tx_ms/op")
			})
		}
	}
}

func freshPostgresDatabase(tb testing.TB) string {
	tb.Helper()
	base := os.Getenv(storetest.URLEnv)
	admin, err := sql.Open("pgx", base)
	if err != nil {
		tb.Fatal(err)
	}
	defer admin.Close()
	name := "sw_plan_bench_" + strings.ToLower(storetest.Unique())
	if _, err := admin.ExecContext(tb.Context(), `CREATE DATABASE `+name); err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		admin, err := sql.Open("pgx", base)
		if err == nil {
			_, _ = admin.ExecContext(context.Background(), `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`)
			_ = admin.Close()
		}
	})
	parsed, err := url.Parse(base)
	if err != nil {
		tb.Fatal(err)
	}
	parsed.Path = "/" + name
	return parsed.String()
}
