package controller

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/settings"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func TestRunDetailCarriesSealedArgumentsWithoutSecretDefaults(t *testing.T) {
	server, tenant := engineRuntimeStore(t)
	authorized := engineRuntimeClaim(t, server, capability.UnitTrigger)
	authorized.Target.NodeID = ""
	commit := "0123456789abcdef0123456789abcdef01234567"
	request, err := runspec.SealRequest(runspec.Request{
		Version: 1, Team: "a", Pipeline: "ci", Mode: runspec.IntakeExecute, Dispatch: runspec.DispatchHost, Origin: runspec.OriginTrigger,
		Git: runspec.Git{Repository: runspec.Repository{Key: "gh:1"}, SHA: commit}, Source: runspec.Source{Ref: commit},
	},
		runspec.IntakeFacts{RunID: "run", AdmittedAt: time.Now(), Provenance: assertedProvenance(t, "ci", "", commit)})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	engineSQL(t, server.Store, `UPDATE runs SET request_json=?,request_hash=? WHERE team='a' AND id='run'`, raw, string(request.Hash))
	plan := nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{ID: "job", Steps: []nodewire.StepSpec{{ID: "s"}}}}}
	body, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	declarations := runspec.CheckoutDeclarations{Version: 1}
	resolved, err := settings.ResolvePlan(settings.PlanInputs{Request: request, Declarations: declarations, Plan: plan})
	if err != nil {
		t.Fatal(err)
	}
	region, token := "us", "fallback-token"
	if _, err := tenant.AcceptPlan(t.Context(), store.PlanAcceptance{
		RunID: "run", Actor: engineActor(authorized),
		Seal: runspec.SealInput{Request: request, Declarations: declarations, Plan: body, Resolved: runspec.Resolved{
			Engine:               engineid.Identity{Version: "v1.0.0", ManifestDigest: "manifest", Pin: engineid.Pin{SDK: engineid.GoSDK, Version: "v1.0.0"}},
			ArgumentDeclarations: []nodewire.ArgumentDescription{{Name: "region", Type: "string", Default: &region}, {Name: "token", Type: "string", Secret: true, Default: &token}},
			Args:                 map[string]string{"region": region, "token": token}, SecretArgs: []string{"token"}, Settings: resolved, Guards: runspec.Guards{Passed: true},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	options, _, api := memberObservationOptions(t, server.Store, nil)
	bearer, err := options.Bearer(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/api/v1/runs/run", nil)
	r.Header.Set("Authorization", "Bearer "+bearer)
	r.Header.Set("Accept", "application/json")
	w := httptest.NewRecorder()
	api.Handler().ServeHTTP(w, r)
	var detail controllerwire.RunDetail
	if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil || w.Code != http.StatusOK {
		t.Fatalf("HTTP %d %s", w.Code, w.Body)
	}
	got := detail.ArgumentDeclarations
	if len(got) != 2 || got[0].Name != "region" || got[0].Default == nil || *got[0].Default != region || got[1].Name != "token" || !got[1].Secret || got[1].Default != nil {
		t.Fatalf("argument declarations = %+v", got)
	}
}
