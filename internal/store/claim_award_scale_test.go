package store_test

import (
	"context"
	"reflect"
	"runtime"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
)

func TestPostgresHostedClaimReadsStayBounded(t *testing.T) {
	storetest.PostgresURL(t)
	config := "SPARKWING_FULL_SCHEDULING_VALIDATION"
	var firstAward store.UnitClaim
	measure := func(jobs int, full bool) (int64, uint64) {
		t.Helper()
		if full {
			t.Setenv(config, "1")
		} else {
			t.Setenv(config, "")
		}
		trace := &store.StatementTrace{}
		st := tracedPlanStore(t, "controller", trace, fixturePolicies(store.Policies{Intake: hostedClaimIntake{}}))
		ctx := t.Context()
		tenant, runID := tracePlanAcceptance(t, st, trace, jobs)
		operator, err := acceptanceBootstrap(ctx, st)
		if err != nil {
			t.Fatal(err)
		}
		authority := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: operator.Capability.Prefix}
		launcher, err := st.AsOperator().ProvisionCapability(ctx, capability.ProvisionSpec{
			Kind: capability.ProvisionService, Authority: &authority, RegistrationID: "service:bound-launcher",
			Subject: capability.Subject{Kind: capability.SubjectService, ID: "bound-launcher"},
			Binding: capability.Binding{Kind: capability.BindingNone}, Grants: []capability.Grant{capability.ClaimsLaunch}, Metered: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		trace.Take()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		trace.Enabled.Store(true)
		claim, err := st.AsOperator().ClaimUnit(ctx, store.UnitDemand{
			CapabilityPrefix: launcher.Capability.Prefix,
			Target:           &store.UnitRef{Kind: capability.UnitNode, RunID: runspec.RunID(runID), NodeID: "barrier"},
		})
		if err != nil {
			t.Fatal(err)
		}
		docs, projected, err := tenant.ReadBootstrapClaimSpec(ctx, runID)
		trace.Enabled.Store(false)
		runtime.ReadMemStats(&after)
		if err != nil {
			t.Fatal(err)
		}
		fullDocs, err := tenant.ReadClaimRunDocuments(ctx, runID)
		if err != nil {
			t.Fatal(err)
		}
		want, err := source.ForExecution(*fullDocs.Spec)
		if err != nil {
			t.Fatal(err)
		}
		if projected == nil || docs.Spec != nil || len(docs.Plan) != 0 {
			t.Fatal("bootstrap award did not use a compact spec projection")
		}
		got, err := source.ForExecution(*projected)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("compact source = %+v, want %+v: %v", got, want, err)
		}
		if firstAward.Kind == "" {
			firstAward = claim
		} else if firstAward.Kind != claim.Kind || firstAward.NodeID != claim.NodeID ||
			firstAward.Award.Holder != claim.Award.Holder || firstAward.Award.Generation != claim.Award.Generation {
			t.Fatalf("award decision differed from full scheduler: %+v vs %+v", claim.Award, firstAward.Award)
		}
		return trace.Take().Statements, after.TotalAlloc - before.TotalAlloc
	}
	_, fullBytes := measure(1000, true)
	smallStatements, smallBytes := measure(10, false)
	largeStatements, largeBytes := measure(1000, false)
	t.Logf("10 jobs: %d statements and %d bytes; 1,000 jobs: %d statements and %d bytes; full scheduler: %d bytes",
		smallStatements, smallBytes, largeStatements, largeBytes, fullBytes)
	const allocationTolerance = 256 << 10
	if largeStatements > smallStatements+2 || largeBytes > smallBytes+allocationTolerance || fullBytes <= largeBytes+allocationTolerance {
		t.Fatal("hosted claim cost grew with plan size or the full-scheduler control did not distinguish the paths")
	}
}

type hostedClaimIntake struct{}

func (hostedClaimIntake) ResolveIntake(ctx context.Context, reader capability.AuthorityResolver, request store.IntakeRequest) (store.IntakePolicyFacts, error) {
	facts, err := (storetest.IntakePolicy{}).ResolveIntake(ctx, reader, request)
	facts.SourceLocation = &runspec.SourceLocation{RemoteURL: "https://github.com/acme/repo", PipelineDir: ".sparkwing"}
	return facts, err
}
