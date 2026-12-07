package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func compactExchangeHTTPFixture(t *testing.T) (*engineFixture, *store.Tenant) {
	t.Helper()
	e, tenant := engineRuntimeStoreOn(t, OpenPostgresTestStore)
	engineRuntimeClaim(t, e, capability.UnitTrigger)
	engineSQL(t, e.Store, `INSERT INTO nodes(team,run_id,node_id,status,ready_at,spec_json,execution_json) VALUES ('a','run','job','pending',1,?,?)`, []byte(`{"id":"job"}`), []byte(`{}`))
	run, err := tenant.ReadRun(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	run.Request.Request.Source.Location = runspec.SourceLocation{RemoteURL: "https://github.com/acme/repo", PipelineDir: ".sparkwing"}
	requestJSON, err := json.Marshal(run.Request)
	if err != nil {
		t.Fatal(err)
	}
	engineSQL(t, e.Store, `UPDATE runs SET request_json=? WHERE team='a' AND id='run'`, requestJSON)
	engineAcceptedFixturePlan(t, e, "a", "run")
	run, err = tenant.ReadRun(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	var plan nodewire.PlanDoc
	if err := json.Unmarshal(run.Plan, &plan); err != nil {
		t.Fatal(err)
	}
	part := runspec.JobSealShared(*run.Spec, plan, []string{"job"})
	hash, err := runspec.CanonicalHash(part)
	if err != nil {
		t.Fatal(err)
	}
	execution := run.Spec.Resolved.Settings.Jobs["job"]
	digest, err := runspec.HostedJobDigest("run", hash, plan.Jobs[0], execution)
	if err != nil {
		t.Fatal(err)
	}
	root, proofs, err := runspec.BuildHostedJobSeals([]runspec.Hash{digest})
	if err != nil {
		t.Fatal(err)
	}
	marshal := func(v any) []byte {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	projection := map[string]any{
		"award_engine": run.Spec.Resolved.Engine, "award_request_hash": run.Request.Hash,
		"resolved": map[string]any{"settings": map[string]any{"options": run.Spec.Resolved.Settings.Options}, "guards": run.Spec.Resolved.Guards},
	}
	engineSQL(t, e.Store, `UPDATE runs SET claim_spec_json=?,compact_exchange_json=?,compact_exchange_root=?,plan_accepted_generation=1 WHERE team='a' AND id='run'`, marshal(projection), marshal(part), root)
	engineSQL(t, e.Store, `UPDATE nodes SET execution_json=?,compact_exchange_seal=? WHERE team='a' AND run_id='run' AND node_id='job'`, marshal(execution), marshal(proofs[0]))
	if _, err := tenant.RecordCreditGrant(t.Context(), store.CreditGrantRequest{Kind: store.CreditGrantFree, AmountMicro: 100 * store.MicroCreditsPerCredit, Reference: "compact-exchange-http", CreatedBy: "fixture"}); err != nil {
		t.Fatal(err)
	}
	e.RunnerPolicy = runnerAdmissionFunc(func(context.Context, string) error { return nil })
	return e, tenant
}

func TestPostgresCompactExchangeNegotiatesOnWire(t *testing.T) {
	for _, tc := range []struct {
		name, header, mode    string
		clearRoot, clearProof bool
	}{
		{name: "present", header: "v1", mode: "1"},
		{name: "default off", header: "v1"},
		{name: "unknown mode", header: "v1", mode: "unknown"},
		{name: "absent", mode: "1"},
		{name: "unknown", header: "v99", mode: "1"},
		{name: "pre-upgrade", header: "v1", mode: "1", clearRoot: true, clearProof: true},
		{name: "missing proof", header: "v1", mode: "1", clearProof: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SPARKWING_COMPACT_EXCHANGE", tc.mode)
			e, _ := compactExchangeHTTPFixture(t)
			if tc.clearRoot {
				engineSQL(t, e.Store, `UPDATE runs SET compact_exchange_root='',compact_exchange_json=NULL WHERE id='run'`)
			}
			if tc.clearProof {
				engineSQL(t, e.Store, `UPDATE nodes SET compact_exchange_seal=NULL WHERE run_id='run'`)
			}
			h := e.Server.Handler()
			token := engineHTTPRoot(t, e, "", "launcher", []capability.Grant{capability.ClaimsLaunch})
			claimed := engineClaimHTTP(t, h, token, http.MethodPost, "/api/v1/launcher/claim", `{"runner_version":"v1","kinds":["node"]}`, http.StatusOK)
			var award controllerwire.ClaimResponse
			if err := json.Unmarshal(claimed.Body.Bytes(), &award); err != nil || award.Claim == nil {
				t.Fatalf("claim: %v", err)
			}
			r := httptest.NewRequest(http.MethodPost, "/api/v1/claims/exchange", strings.NewReader(`{}`))
			r.Header.Set("Authorization", "Bearer "+award.Claim.Capability)
			r.Header.Set("Content-Type", "application/json")
			if tc.header != "" {
				r.Header.Set(controllerwire.CompactExchangeHeader, tc.header)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			var exchanged controllerwire.ExchangeResponse
			if rec.Code != http.StatusOK {
				t.Fatalf("exchange returned HTTP %d: %s", rec.Code, rec.Body)
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &exchanged); err != nil {
				t.Fatal(err)
			}
			if exchanged.Claim.Accepted == nil {
				t.Fatal("exchange omitted acceptance")
			}
			if got, want := exchanged.Claim.Accepted.JobSeal != nil, tc.mode == "1" && tc.header == "v1" && !tc.clearProof; got != want {
				t.Fatalf("compact=%t, want %t", got, want)
			}
			if tc.mode != "1" {
				accepted := exchanged.Claim.Accepted
				hint := localhostwire.AcceptedIdentity{RunID: "run", RequestHash: string(accepted.Spec.Request.Hash), SpecHash: string(accepted.Spec.Hash), PlanHash: string(accepted.PlanHash), Generation: 1}
				r := httptest.NewRequest(http.MethodGet, "/api/v1/runs/run/local-host/nodes/job/snapshot", nil)
				r.Header.Set("Authorization", "Bearer "+exchanged.Claim.Capability)
				r.Header.Set(controllerwire.CompactExchangeHeader, "v1")
				r.Header.Set(localhostwire.AcceptedHeldHeader, hint.Format())
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, r)
				var snap localhostwire.LocalNodeSnapshot
				if rec.Code != http.StatusOK || rec.Header().Get(controllerwire.CompactExchangeRootHeader) != "" ||
					rec.Header().Get(localhostwire.AcceptedOmittedHeader) != "" || json.Unmarshal(rec.Body.Bytes(), &snap) != nil || snap.RunSnapshot.Run.Spec == nil {
					t.Fatalf("compact-disabled startup did not return full documents: HTTP %d", rec.Code)
				}
			}
			if tc.name == "present" {
				for _, format := range []string{"v1", "", "v99"} {
					r := httptest.NewRequest(http.MethodGet, "/api/v1/runs/run/local-host/nodes/job/snapshot", nil)
					r.Header.Set("Authorization", "Bearer "+exchanged.Claim.Capability)
					if format != "" {
						r.Header.Set(controllerwire.CompactExchangeHeader, format)
					}
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, r)
					if rec.Code != http.StatusOK {
						t.Fatalf("startup snapshot HTTP %d: %s", rec.Code, rec.Body)
					}
					root := rec.Header().Get(controllerwire.CompactExchangeRootHeader)
					if generation := rec.Header().Get(localhostwire.AcceptedGenerationHeader); format == "v1" && generation != "1" {
						t.Fatalf("compact startup served acceptance generation %q", generation)
					}
					if (root != "") != (format == "v1") || root != "" && root != string(exchanged.Claim.Accepted.JobSeal.Root) {
						t.Fatalf("unexpected startup root for compact format %q", format)
					}
				}
			}
		})
	}
}

func TestPostgresCompactExchangeDoesNotProjectDirectRunner(t *testing.T) {
	t.Setenv("SPARKWING_COMPACT_EXCHANGE", "1")
	e, _ := compactExchangeHTTPFixture(t)
	engineHTTPRoot(t, e, "a", "direct", []capability.Grant{capability.NodesClaim})
	claim, err := e.Store.AsOperator().ClaimUnit(t.Context(), store.UnitDemand{CapabilityPrefix: "direct", Target: &store.UnitRef{Kind: capability.UnitNode, RunID: "run", NodeID: "job"}})
	if err != nil {
		t.Fatal(err)
	}
	reply, err := e.claimedUnitProjected(t.Context(), claim, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Accepted == nil || reply.Accepted.JobSeal != nil {
		t.Fatal("direct runner did not receive the full accepted reply")
	}
}
