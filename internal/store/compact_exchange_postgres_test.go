package store_test

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func compactExchangeFixture(t *testing.T, s *store.Store, jobs int, noRoot ...bool) (*store.Tenant, runspec.NodeRef, store.UnitClaim) {
	t.Helper()
	ctx := t.Context()
	tenant, request, err := storePlanSealRequestFor(ctx, s, fmt.Sprintf("compact-%d", jobs), false, func(input *store.IntakeRequest, doc *nodewire.PlanDoc) {
		input.Request.Dispatch = runspec.DispatchController
		input.Request.RequestedArgs = nil
		doc.Jobs = planOfLeaves(jobs)
		for i := range doc.Jobs {
			doc.Jobs[i].Needs = nil
		}
	})
	if err != nil {
		t.Fatalf("prepare acceptance: %v", err)
	}
	if _, err = tenant.AcceptPlan(ctx, request); err != nil {
		t.Fatalf("accept plan: %v", err)
	}
	var root string
	if err := s.DB().QueryRowContext(ctx, `SELECT compact_exchange_root FROM runs WHERE id=$1`, request.RunID).Scan(&root); err != nil || (root != "") == (len(noRoot) > 0 && noRoot[0]) {
		t.Fatalf("accepted compact root %q: %v", root, err)
	}
	operator, err := acceptanceBootstrap(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	operatorRef := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: operator.Capability.Prefix}
	launcher, err := s.AsOperator().ProvisionCapability(ctx, capability.ProvisionSpec{
		Kind: capability.ProvisionService, Authority: &operatorRef,
		RegistrationID: fmt.Sprintf("service:compact-%d", jobs), Subject: capability.Subject{Kind: capability.SubjectService, ID: fmt.Sprintf("compact-%d", jobs)}, Binding: capability.Binding{Kind: capability.BindingNone}, Grants: []capability.Grant{capability.ClaimsLaunch}, Metered: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ref := runspec.NodeRef{RunID: runspec.RunID(request.RunID), NodeID: "barrier"}
	claim, err := s.AsOperator().ClaimUnit(ctx, store.UnitDemand{CapabilityPrefix: launcher.Capability.Prefix, Target: &store.UnitRef{Kind: capability.UnitNode, RunID: ref.RunID, NodeID: ref.NodeID}})
	if err != nil {
		t.Fatalf("claim node: %v", err)
	}
	return tenant, ref, claim
}

func TestPostgresCompactExchangeReadsOneJob(t *testing.T) {
	t.Setenv("SPARKWING_COMPACT_EXCHANGE", "1")
	t.Setenv("SPARKWING_BOUNDED_SCHEDULING", "1")
	storetest.PostgresURL(t)
	var queries []string
	trace := &store.StatementTrace{BeforeStatement: func(q string) { queries = append(queries, q) }}
	s := tracedPlanStore(t, "controller", trace)
	for _, size := range []int{10, 1000} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			tenant, ref, claim := compactExchangeFixture(t, s, size)
			issued, err := s.AsOperator().ExchangeCapability(t.Context(), capability.ExchangeSpec{BootstrapPrefix: claim.Award.CapabilityPrefix, CompactJob: true})
			if err != nil {
				t.Fatal(err)
			}
			trace.Take()
			queries = nil
			trace.Enabled.Store(true)
			docs, seal, err := tenant.ReadCompactExchangeDocuments(t.Context(), ref, issued.Capability.Prefix)
			trace.Enabled.Store(false)
			got := trace.Take()
			if err != nil || seal == nil || docs.Spec == nil || len(docs.Spec.Resolved.Settings.Jobs) != 1 {
				t.Fatalf("compact reply: seal=%v error=%v", seal != nil, err)
			}
			if got.Statements != 5 {
				t.Fatalf("compact read issued %d statements, want five", got.Statements)
			}
			for _, q := range queries {
				if strings.Contains(q, "plan_json") || strings.Contains(q, "r.spec_json") {
					t.Fatalf("compact read materialized full documents: %s", q)
				}
			}
			wrong := ref
			wrong.NodeID = "leaf-0000"
			if _, seal, err := tenant.ReadCompactExchangeDocuments(t.Context(), wrong, issued.Capability.Prefix); err != nil || seal != nil {
				t.Fatalf("different job returned a compact seal: %v", err)
			}
			if _, err := s.DB().ExecContext(t.Context(), `UPDATE nodes SET spec_json=$1 WHERE run_id=$2 AND node_id=$3`, []byte(`{"id":"barrier","steps":[{"id":"forged"}]}`), ref.RunID, ref.NodeID); err != nil {
				t.Fatal(err)
			}
			if _, seal, err := tenant.ReadCompactExchangeDocuments(t.Context(), ref, issued.Capability.Prefix); err == nil || seal != nil {
				t.Fatal("compact store read accepted a changed job")
			}
		})
	}
}

func TestPostgresCompactExchangeTerminalCheckRejectsCoordinatedDrift(t *testing.T) {
	t.Setenv("SPARKWING_COMPACT_EXCHANGE", "1")
	t.Setenv("SPARKWING_BOUNDED_SCHEDULING", "1")
	storetest.PostgresURL(t)
	s := tracedPlanStore(t, "controller", &store.StatementTrace{})
	tenant, ref, claim := compactExchangeFixture(t, s, 1)
	ctx := t.Context()
	issued, err := s.AsOperator().ExchangeCapability(ctx, capability.ExchangeSpec{BootstrapPrefix: claim.Award.CapabilityPrefix, CompactJob: true})
	if err != nil {
		t.Fatal(err)
	}
	prefix := issued.Capability.Prefix
	actor := runstate.Actor{Kind: runstate.ActorHolder, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: prefix}, CapabilityPrefix: prefix, NodeFence: runspec.NodeFence{RunID: ref.RunID, NodeID: ref.NodeID, Holder: claim.Award.Holder, Generation: claim.Award.Generation}}
	binding := runstate.CapacityBinding{RunID: string(ref.RunID), NodeID: string(ref.NodeID), Generation: int64(actor.Generation)}
	if admitted, err := tenant.MayStart(ctx, binding, actor); err != nil || admitted.Kind != runstate.AcquireGranted {
		t.Fatalf("capacity: %+v, %v", admitted, err)
	}
	started, err := tenant.TransitionNode(ctx, store.StartNode{Ref: ref, Actor: actor, SourceAttempt: new(runspec.AttemptOrdinal(0))})
	if err != nil {
		t.Fatal(err)
	}
	docs, seal, err := tenant.ReadCompactExchangeDocuments(ctx, ref, prefix)
	if err != nil || seal == nil {
		t.Fatalf("compact reply: %v", err)
	}
	var plan nodewire.PlanDoc
	if err := json.Unmarshal(docs.Plan, &plan); err != nil {
		t.Fatal(err)
	}
	part := runspec.JobSealShared(*docs.Spec, plan, append(seal.Identifiers, "zz-forged-identifier"))
	for _, field := range []string{"spec", "plan", "request"} {
		changed := part
		switch field {
		case "spec":
			changed.Spec.Hash = "forged-spec"
		case "plan":
			changed.Spec.PlanHash = "forged-plan"
		case "request":
			changed.Spec.Request.Hash = "forged-request"
		}
		replaceCompactJobProjection(t, s, ref, docs, plan.Jobs[0], changed)
		if _, _, err := tenant.ReadCompactExchangeDocuments(ctx, ref, prefix); err == nil || !strings.Contains(err.Error(), "projection differs from the run hashes") {
			t.Fatalf("compact exchange accepted a changed %s hash: %v", field, err)
		}
	}
	replaceCompactJobProjection(t, s, ref, docs, plan.Jobs[0], part)
	_, err = tenant.TransitionNode(ctx, store.ReportNode{Ref: ref, Actor: actor, SourceAttempt: &started.Attempt, Outcome: runstate.NodeSuccess, Result: &runstate.NodeResult{Outcome: runstate.NodeSuccess}})
	if err == nil || !strings.Contains(err.Error(), "compact exchange differs from the accepted documents") {
		t.Fatalf("terminal comparison: %v", err)
	}
	run, err := tenant.ReadRun(ctx, string(ref.RunID))
	if err != nil || run.FinishedAt != nil {
		t.Fatalf("terminal verdict committed: %v", err)
	}
}

func replaceCompactJobProjection(t *testing.T, s *store.Store, ref runspec.NodeRef, docs store.ClaimRunDocuments, job nodewire.JobSpec, part runspec.JobSealContent) {
	t.Helper()
	ctx := t.Context()
	shared, err := runspec.CanonicalHash(part)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := runspec.HostedJobDigest(string(ref.RunID), shared, job, docs.Spec.Resolved.Settings.Jobs[string(ref.NodeID)])
	if err != nil {
		t.Fatal(err)
	}
	root, proofs, err := runspec.BuildHostedJobSeals([]runspec.Hash{digest})
	if err != nil {
		t.Fatal(err)
	}
	rawPart, err := json.Marshal(part)
	if err != nil {
		t.Fatal(err)
	}
	rawProof, err := json.Marshal(proofs[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().ExecContext(ctx, `UPDATE runs SET compact_exchange_json=$1,compact_exchange_root=$2 WHERE id=$3`, rawPart, root, ref.RunID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().ExecContext(ctx, `UPDATE nodes SET compact_exchange_seal=$1 WHERE run_id=$2 AND node_id=$3`, rawProof, ref.RunID, ref.NodeID); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresCompactDocumentReadStaysInTeam(t *testing.T) {
	t.Setenv("SPARKWING_COMPACT_EXCHANGE", "1")
	t.Setenv("SPARKWING_BOUNDED_SCHEDULING", "1")
	storetest.PostgresURL(t)
	s := tracedPlanStore(t, "controller", &store.StatementTrace{})
	tenant, ref, claim := compactExchangeFixture(t, s, 1)
	ctx := t.Context()
	issued, err := s.AsOperator().ExchangeCapability(ctx, capability.ExchangeSpec{BootstrapPrefix: claim.Award.CapabilityPrefix, CompactJob: true})
	if err != nil {
		t.Fatal(err)
	}
	shadowScopedJobs(t, s, true, `UPDATE scoped_nodes SET team='foreign',compact_exchange_seal=convert_to('{}','UTF8')`)
	_, seal, err := tenant.ReadCompactExchangeDocuments(ctx, ref, issued.Capability.Prefix)
	if err != nil || seal == nil || seal.Root == "foreign-root" {
		t.Fatalf("scoped compact read returned %v, %v", seal, err)
	}
}

func shadowScopedJobs(t *testing.T, s *store.Store, includeRuns bool, changeForeignNode string) {
	t.Helper()
	ctx := t.Context()
	runCommands := []string{
		`CREATE TABLE scoped_runs AS SELECT * FROM runs WHERE false`,
		`INSERT INTO scoped_runs SELECT * FROM runs`,
		`UPDATE scoped_runs SET team='foreign',compact_exchange_root='foreign-root'`,
		`INSERT INTO scoped_runs SELECT * FROM runs`,
		`ALTER TABLE runs RENAME TO original_runs`,
		`ALTER TABLE scoped_runs RENAME TO runs`,
	}
	commands := []string{
		`CREATE TABLE scoped_nodes AS SELECT * FROM nodes WHERE false`,
		`INSERT INTO scoped_nodes SELECT * FROM nodes`,
		changeForeignNode,
		`INSERT INTO scoped_nodes SELECT * FROM nodes`,
		`ALTER TABLE nodes RENAME TO original_nodes`,
		`ALTER TABLE scoped_nodes RENAME TO nodes`,
	}
	if includeRuns {
		commands = append(commands, runCommands...)
	}
	for _, command := range commands {
		if _, err := s.DB().ExecContext(ctx, command); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPostgresClockedCapacityJobReadStaysInTeam(t *testing.T) {
	t.Setenv("SPARKWING_COMPACT_EXCHANGE", "1")
	t.Setenv("SPARKWING_BOUNDED_SCHEDULING", "1")
	storetest.PostgresURL(t)
	s := tracedPlanStore(t, "controller", &store.StatementTrace{})
	tenant, ref, claim := compactExchangeFixture(t, s, 1)
	ctx := t.Context()
	issued, err := s.AsOperator().ExchangeCapability(ctx, capability.ExchangeSpec{BootstrapPrefix: claim.Award.CapabilityPrefix})
	if err != nil {
		t.Fatal(err)
	}
	prefix := issued.Capability.Prefix
	actor := runstate.Actor{
		Kind: runstate.ActorHolder, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: prefix}, CapabilityPrefix: prefix,
		NodeFence: runspec.NodeFence{RunID: ref.RunID, NodeID: ref.NodeID, Holder: claim.Award.Holder, Generation: claim.Award.Generation},
	}
	shadowScopedJobs(t, s, false, `UPDATE scoped_nodes SET team='foreign',execution_json=convert_to('invalid','UTF8'),spec_json=convert_to('invalid','UTF8')`)
	binding := runstate.CapacityBinding{RunID: string(ref.RunID), NodeID: string(ref.NodeID), Generation: int64(actor.Generation)}
	got, err := tenant.MayStart(ctx, binding, actor)
	if err != nil || got.Kind != runstate.AcquireGranted {
		t.Fatalf("scoped capacity = %+v, %v", got, err)
	}
	if _, err := tenant.TransitionNode(ctx, store.StartNode{Ref: ref, Actor: actor, SourceAttempt: new(runspec.AttemptOrdinal(0))}); err != nil {
		t.Fatalf("scoped start read: %v", err)
	}
}

func TestPostgresPlanAcceptedWithoutCompactExchangeKeepsFullReply(t *testing.T) {
	base := storetest.PostgresURL(t)
	t.Setenv("SPARKWING_COMPACT_EXCHANGE", "")
	s := tracedPlanStore(t, "controller", &store.StatementTrace{})
	tenant, ref, claim := compactExchangeFixture(t, s, 1, true)
	ctx := t.Context()
	issued, err := s.AsOperator().ExchangeCapability(ctx, capability.ExchangeSpec{BootstrapPrefix: claim.Award.CapabilityPrefix, CompactJob: true})
	if err != nil {
		t.Fatal(err)
	}
	var db string
	var projection, proof bool
	if err := s.DB().QueryRowContext(ctx, `SELECT current_database(),r.compact_exchange_json IS NOT NULL,n.compact_exchange_seal IS NOT NULL
 FROM runs r JOIN nodes n ON n.team=r.team AND n.run_id=r.id WHERE r.team=$1 AND r.id=$2 AND n.node_id=$3`, tenant.Team(), ref.RunID, ref.NodeID).Scan(&db, &projection, &proof); err != nil || projection || proof {
		t.Fatalf("acceptance with compact exchange disabled: projection=%v proof=%v error=%v", projection, proof, err)
	}
	dsn, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	dsn.Path = "/" + db
	t.Setenv("SPARKWING_COMPACT_EXCHANGE", "1")
	reopened, err := store.OpenPostgres(ctx, dsn.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := reopened.Close(); err != nil {
			t.Error(err)
		}
	})
	recovered, err := reopened.ForTeam(ctx, tenant.Team())
	if err != nil {
		t.Fatal(err)
	}
	if _, seal, err := recovered.ReadCompactExchangeDocuments(ctx, ref, issued.Capability.Prefix); err != nil || seal != nil {
		t.Fatalf("run accepted without a projection returned compact data: seal=%v error=%v", seal != nil, err)
	}
}
