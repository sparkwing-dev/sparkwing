package controller

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

type replayMembershipFixture struct {
	e         *engineFixture
	tenant    *store.Tenant
	handler   http.Handler
	bearer    string
	authority capability.AuthorityRef
	host      *client.LocalHostClient
}

type engineStoreOpener func(*testing.T, ...store.Option) *store.Store

func forEachReplayDialect(t *testing.T, test func(*testing.T, engineStoreOpener)) {
	t.Helper()
	for _, dialect := range []struct {
		name string
		open engineStoreOpener
	}{{"sqlite", openEngineSQLite}, {"postgres", OpenPostgresTestStore}} {
		t.Run(dialect.name, func(t *testing.T) { test(t, dialect.open) })
	}
}

func newReplayMembershipFixture(t *testing.T, open engineStoreOpener) *replayMembershipFixture {
	t.Helper()
	ctx := t.Context()
	e, tenant := engineRuntimeStoreOn(t, open)
	owner := engineRuntimeClaim(t, e, capability.UnitTrigger)
	job := func(id, group string, generators ...string) nodewire.JobSpec {
		spec := nodewire.JobSpec{ID: id, Steps: []nodewire.StepSpec{{ID: "body"}}, Closures: nodewire.ClosureSpec{Generate: generators}}
		if group != "" {
			spec.Groups = []string{group}
		}
		return spec
	}
	base := []nodewire.JobSpec{job("root", "", "ancestors"), job("foreign", "", "strangers")}
	for _, spec := range base {
		raw, err := json.Marshal(spec)
		if err != nil {
			t.Fatal(err)
		}
		hash, err := runspec.CanonicalHash(spec)
		if err != nil {
			t.Fatal(err)
		}
		engineSQL(t, e.Store, `INSERT INTO nodes(team,run_id,node_id,status,outcome,generation,attempt,finished_at,expansion,spec_json,spec_hash,execution_json)
        VALUES ('a','run',?,'done','success',3,2,1,'expected',?,?,?)`, spec.ID, raw, hash, []byte("{}"))
	}
	engineAcceptedFixturePlanDoc(t, e, "a", "run", nodewire.PlanDoc{Jobs: base})
	e.VersionPolicy = engineVersionPolicy(&engineVersionFake{})
	e.RunnerPolicy = runnerAdmissionFunc(func(context.Context, string) error { return nil })
	handler := e.Server.WithEngineController(e.EngineController).Handler()
	expand := func(source string, jobs ...nodewire.JobSpec) {
		body, err := json.Marshal(nodewire.PlanDoc{Jobs: jobs})
		if err != nil {
			t.Fatal(err)
		}
		engineClaimHTTP(t, handler, nativeClaimPresentation(t, e, owner), http.MethodPost, "/api/v1/runs/run/jobs/"+source+"/expansion",
			`{"source_generation":3,"body":`+string(body)+`,"registration":{"version":1}}`, http.StatusOK)
	}
	expand("root", job("source", "ancestors", "children"), job("uncle", "ancestors"))
	expand("foreign", job("stranger", "strangers"))
	engineSQL(t, e.Store, `UPDATE nodes SET status='done',outcome='success',generation=3,attempt=2,finished_at=1 WHERE team='a' AND run_id='run' AND node_id='source'`)
	expand("source", job("target", "children"), job("peer", "children"))
	engineSQL(t, e.Store, `UPDATE nodes SET ready_at=1,queue_started_at=1 WHERE team='a' AND run_id='run' AND node_id='target'`)
	claim, err := e.Store.AsOperator().ClaimUnit(ctx, store.UnitDemand{CapabilityPrefix: "runner", Target: &store.UnitRef{Kind: capability.UnitNode, RunID: "run", NodeID: "target"}})
	if err != nil {
		t.Fatalf("direct node award for target: %v", err)
	}
	principal, err := e.Store.AsOperator().LookupCapability(ctx, sha256.Sum256(claim.Bearer))
	if err != nil {
		t.Fatal(err)
	}
	bearer := nativeClaimPresentation(t, e, capability.Authorized{Principal: principal, Binding: principal.Capability.Binding, Target: capability.Target{Team: "a", RunID: "run", NodeID: "target"}})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	host, err := client.NewNodeHostClient(client.EngineOptions{URL: server.URL, HTTP: server.Client(), Bearer: func(context.Context) (string, error) { return bearer, nil }}, "run", "target")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Close() })
	return &replayMembershipFixture{e: e, tenant: tenant, handler: handler, bearer: bearer, authority: principal.Authority, host: host}
}

func TestReplayMembershipListsOnlyTheAwardedJobsGeneratorAncestry(t *testing.T) {
	forEachReplayDialect(t, testReplayMembershipListsOnlyTheAwardedJobsGeneratorAncestry)
}

func testReplayMembershipListsOnlyTheAwardedJobsGeneratorAncestry(t *testing.T, open engineStoreOpener) {
	f := newReplayMembershipFixture(t, open)
	membership, bound, err := f.host.ReadReplayMembership(t.Context())
	if err != nil || !bound {
		t.Fatalf("job-bound replay membership: bound=%v %v", bound, err)
	}
	persisted, err := f.tenant.ReadSnapshot(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	bodies := map[runspec.NodeID]string{}
	for _, expansion := range persisted.Expansions {
		bodies[expansion.Source.NodeID] = expansion.BodyHash
	}
	want := runstate.ReplayMembership{Expansions: []runstate.ReplayExpansion{
		{Source: runspec.NodeRef{RunID: "run", NodeID: "source"}, SourceGeneration: 3, BodyHash: bodies["source"], Members: []string{"target", "peer"}},
		{Source: runspec.NodeRef{RunID: "run", NodeID: "root"}, SourceGeneration: 3, BodyHash: bodies["root"], Members: []string{"source", "uncle"}},
	}}
	if !reflect.DeepEqual(membership, want) {
		t.Fatalf("replay membership = %+v, want %+v", membership, want)
	}
	if _, err := f.host.ReadNode(t.Context(), runspec.NodeRef{RunID: "run", NodeID: "peer"}); !replayRefused(err, hosterr.Forbidden) {
		t.Fatalf("ordinary sibling read = %v, want the unchanged award refusal", err)
	}
}

func TestReplayMembershipRefusesAnotherJobRunOrTeam(t *testing.T) {
	forEachReplayDialect(t, testReplayMembershipRefusesAnotherJobRunOrTeam)
}

func testReplayMembershipRefusesAnotherJobRunOrTeam(t *testing.T, open engineStoreOpener) {
	f := newReplayMembershipFixture(t, open)
	engineClaimHTTP(t, f.handler, f.bearer, http.MethodGet, "/api/v1/runs/run/local-host/nodes/peer/replay-membership", "", http.StatusForbidden)
	engineClaimHTTP(t, f.handler, f.bearer, http.MethodGet, "/api/v1/runs/other/local-host/nodes/target/replay-membership", "", http.StatusNotFound)
	for name, ref := range map[string]runspec.NodeRef{"sibling": {RunID: "run", NodeID: "peer"}, "other_run": {RunID: "other", NodeID: "target"}} {
		if _, err := f.tenant.ReadReplayMembership(t.Context(), f.authority, ref); !replayRefused(err, hosterr.Forbidden) {
			t.Fatalf("%s membership through the store = %v, want a binding refusal", name, err)
		}
	}
	engineSQL(t, f.e.Store, `INSERT INTO teams(name,created_at,updated_at) VALUES ('b',1,1)`)
	other, err := f.e.Store.ForTeam(t.Context(), "b")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.ReadReplayMembership(t.Context(), f.authority, runspec.NodeRef{RunID: "run", NodeID: "target"}); err == nil {
		t.Fatal("another team's tenant served a team a award")
	}
}

func TestReplayMembershipRefusesAStaleAward(t *testing.T) {
	forEachReplayDialect(t, testReplayMembershipRefusesAStaleAward)
}

func testReplayMembershipRefusesAStaleAward(t *testing.T, open engineStoreOpener) {
	for name, stale := range map[string]string{
		"run_finished":  `UPDATE runs SET status='success',finished_at=1 WHERE team='a' AND id='run'`,
		"run_cancelled": `UPDATE runs SET cancel_requested_at=1 WHERE team='a' AND id='run'`,
		"job_cancelled": `UPDATE nodes SET cancel_requested_at=1 WHERE team='a' AND run_id='run' AND node_id='target'`,
		"reclaimed":     `UPDATE nodes SET claimed_by='another-holder' WHERE team='a' AND run_id='run' AND node_id='target'`,
		"regenerated":   `UPDATE nodes SET generation=generation+1 WHERE team='a' AND run_id='run' AND node_id='target'`,
		"lease_expired": `UPDATE nodes SET lease_expires_at=1 WHERE team='a' AND run_id='run' AND node_id='target'`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newReplayMembershipFixture(t, open)
			if _, err := f.tenant.ReadReplayMembership(t.Context(), f.authority, runspec.NodeRef{RunID: "run", NodeID: "target"}); err != nil {
				t.Fatalf("live award before %s: %v", name, err)
			}
			engineSQL(t, f.e.Store, stale)
			if _, err := f.tenant.ReadReplayMembership(t.Context(), f.authority, runspec.NodeRef{RunID: "run", NodeID: "target"}); !replayRefused(err, hosterr.Forbidden) {
				t.Fatalf("membership after %s = %v, want a binding refusal", name, err)
			}
		})
	}
}

// safety: the schema keeps a work award a node unit, so only grant, delivery, audience and attempt can differ here.
func TestReplayMembershipRefusesAnAwardOfAnotherKindOrAttempt(t *testing.T) {
	forEachReplayDialect(t, testReplayMembershipRefusesAnAwardOfAnotherKindOrAttempt)
}

func testReplayMembershipRefusesAnAwardOfAnotherKindOrAttempt(t *testing.T, open engineStoreOpener) {
	for _, variant := range []string{"without_data_read", "bootstrap_delivery", "nodehost_audience", "attempt_advanced"} {
		t.Run(variant, func(t *testing.T) {
			f := newReplayMembershipFixture(t, open)
			ref := runspec.NodeRef{RunID: "run", NodeID: "target"}
			if _, err := f.tenant.ReadReplayMembership(t.Context(), f.authority, ref); err != nil {
				t.Fatalf("live award before %s: %v", variant, err)
			}
			var raw []byte
			if err := teststore.SQL(t, f.e.Store).QueryRowContext(t.Context(), `SELECT authority_json FROM capabilities WHERE prefix='`+f.authority.ID+`'`).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var record store.CapabilityRecord
			if err := json.Unmarshal(raw, &record); err != nil {
				t.Fatal(err)
			}
			award := &record.Value
			switch variant {
			case "without_data_read":
				award.Grants = slices.DeleteFunc(award.Grants, func(g capability.Grant) bool { return g == capability.DataRead })
			case "bootstrap_delivery":
				award.Delivery = capability.DeliveryBootstrap
				engineSQL(t, f.e.Store, `UPDATE capabilities SET delivery_purpose='bootstrap' WHERE prefix=?`, f.authority.ID)
			case "nodehost_audience":
				award.Audience = capability.NodeHost
				engineSQL(t, f.e.Store, `UPDATE capabilities SET audience='nodehost' WHERE prefix=?`, f.authority.ID)
			case "attempt_advanced":
				award.Binding.Attempt = 2
				engineSQL(t, f.e.Store, `UPDATE nodes SET status='running',started_at=1,attempt=3 WHERE team='a' AND run_id='run' AND node_id='target'`)
			}
			encoded, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			grants, err := json.Marshal(award.Grants)
			if err != nil {
				t.Fatal(err)
			}
			engineSQL(t, f.e.Store, `UPDATE capabilities SET authority_json=?,grants=? WHERE prefix=?`, encoded, grants, f.authority.ID)
			if _, err := f.tenant.ReadReplayMembership(t.Context(), f.authority, ref); !replayRefused(err, hosterr.Forbidden) {
				t.Fatalf("membership for an award %s = %v, want a binding refusal", variant, err)
			}
		})
	}
}

func TestReplayMembershipRefusesALiveAwardTheJobNoLongerNames(t *testing.T) {
	forEachReplayDialect(t, testReplayMembershipRefusesALiveAwardTheJobNoLongerNames)
}

func testReplayMembershipRefusesALiveAwardTheJobNoLongerNames(t *testing.T, open engineStoreOpener) {
	f := newReplayMembershipFixture(t, open)
	ref := runspec.NodeRef{RunID: "run", NodeID: "target"}
	if _, err := f.tenant.ReadReplayMembership(t.Context(), f.authority, ref); err != nil {
		t.Fatalf("live award before the job names another: %v", err)
	}
	engineSQL(t, f.e.Store, `UPDATE nodes SET capability_prefix='another-award' WHERE team='a' AND run_id='run' AND node_id='target'`)
	if _, err := f.tenant.ReadReplayMembership(t.Context(), f.authority, ref); !replayRefused(err, hosterr.Forbidden) {
		t.Fatalf("membership for an award the job no longer names = %v, want a binding refusal", err)
	}
}

func TestReplayMembershipRefusesAPersistedMemberThatDriftedFromAcceptance(t *testing.T) {
	forEachReplayDialect(t, testReplayMembershipRefusesAPersistedMemberThatDriftedFromAcceptance)
}

func testReplayMembershipRefusesAPersistedMemberThatDriftedFromAcceptance(t *testing.T, open engineStoreOpener) {
	for _, member := range []string{"peer", "uncle"} {
		t.Run(member, func(t *testing.T) {
			f := newReplayMembershipFixture(t, open)
			engineSQL(t, f.e.Store, `UPDATE nodes SET spec_hash='tampered' WHERE team='a' AND run_id='run' AND node_id=?`, member)
			if _, _, err := f.host.ReadReplayMembership(t.Context()); !replayRefused(err, hosterr.PlanDrift) {
				t.Fatalf("membership with a drifted %s = %v, want plan_drift", member, err)
			}
		})
	}
}

func replayRefused(err error, code apierr.Code) bool {
	var refused *apierr.Error
	return errors.As(err, &refused) && refused.Code == code
}
