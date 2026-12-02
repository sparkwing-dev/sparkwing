package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/nodehost"
	runners "github.com/sparkwing-dev/sparkwing/internal/runners/award"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func TestReconcileAwardNegotiatesAcrossPeerVersions(t *testing.T) {
	for _, test := range []struct {
		name                    string
		newOwner, newController bool
	}{
		{"old owner and old controller", false, false},
		{"old owner and new controller", false, true},
		{"new owner and old controller", true, false},
		{"new owner and new controller", true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newHeldSnapshotFixture(t, nil)
			f.server.WithEngineController(f.server.engine.EngineController)
			plan := nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{ID: "build", Steps: []nodewire.StepSpec{{ID: "body"}}}}}
			acceptCapacityDocument(t, f.server, f.tenant, f.owner, plan)
			f.ready(t, "build")
			var requestFormat, responseFormat string
			var response controllerwire.ReconcileResponse
			handler := f.server.Handler()
			httpClient := &http.Client{Transport: localHostRoundTripper{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requestFormat = r.Header.Get(controllerwire.ReconcileAwardRequestHeader)
				if !test.newController {
					r.Header.Del(controllerwire.ReconcileAwardRequestHeader)
				}
				recorder := httptest.NewRecorder()
				handler.ServeHTTP(recorder, r)
				responseFormat = recorder.Header().Get(controllerwire.ReconcileAwardResponseHeader)
				if recorder.Code == http.StatusOK {
					if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
						t.Errorf("reconcile response decode: %v", err)
					}
				}
				for k, v := range recorder.Header() {
					w.Header()[k] = v
				}
				w.WriteHeader(recorder.Code)
				_, _ = w.Write(recorder.Body.Bytes())
			})}}
			transport, err := client.NewEngineClient(client.EngineOptions{URL: f.url, HTTP: httpClient, Bearer: func(context.Context) (string, error) { return f.bearer, nil }})
			if err != nil {
				t.Fatal(err)
			}
			if test.newOwner {
				remote := nodehost.RemoteOwnerStore{Controller: transport}
				ref := runspec.NodeRef{RunID: "run", NodeID: "build"}
				result, err := remote.ReconcileNode(t.Context(), store.ReconcileRequest{Ref: ref, Policy: runstate.SourceNone})
				if err != nil || result.Kind != runstate.Execute {
					t.Fatalf("new owner got %q: %v", result.Kind, err)
				}
				if err := f.host.AdoptClaim(t.Context(), result); err != nil {
					t.Fatalf("adopt from reconcile: %v", err)
				}
				if requestFormat != controllerwire.ReconcileFenceFormat {
					t.Fatalf("new owner sent marker %q", requestFormat)
				}
			} else {
				result, err := transport.ReconcileJob(t.Context(), "run", "build", controllerwire.ReconcileRequest{Policy: "none"})
				if err != nil || result.Kind != string(runstate.Execute) || requestFormat != "" {
					t.Fatalf("legacy owner got %q with marker %q: %v", result.Kind, requestFormat, err)
				}
			}
			if test.newOwner && test.newController {
				if responseFormat != controllerwire.ReconcileFenceFormat || response.Fence == nil || response.Claim != nil {
					t.Fatal("negotiated reconcile did not return only its marked fence")
				}
			} else {
				if responseFormat != "" || response.Fence != nil || response.Claim == nil {
					t.Fatal("legacy reconcile did not return its full award")
				}
				if err := runners.ValidateAward(*response.Claim, capability.DeliveryDirect); err != nil {
					t.Fatalf("legacy award validation: %v", err)
				}
				if len(response.Claim.Accepted.Plan) == 0 {
					t.Fatal("legacy award omitted the accepted plan")
				}
			}
		})
	}
}

func TestReconciledFenceRefusesMismatchedClaimGeneration(t *testing.T) {
	server, tenant, owner := engineOwnerWithPendingJob(t)
	result, err := tenant.ReconcileNode(t.Context(), store.ReconcileRequest{
		Ref: runspec.NodeRef{RunID: "run", NodeID: "job"}, Policy: runstate.SourceNone, Actor: engineActor(owner),
	})
	if err != nil || result.Claim == nil || result.Kind != runstate.Execute {
		t.Fatalf("fixture did not award execution: %v", err)
	}
	if _, err := server.reconciledFence(t.Context(), "a", result); err != nil {
		t.Fatalf("reconcile rejected its own award: %v", err)
	}
	result.Claim.Generation++
	if _, err := server.reconciledFence(t.Context(), "a", result); err == nil || err.Error() != "reconciliation award differs from its persisted job fence" {
		t.Fatalf("expected a mismatched-fence refusal, got %v", err)
	}
}
