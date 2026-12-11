package nodehost

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/admission"
	"github.com/sparkwing-dev/sparkwing/internal/controller"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func TestLocalAttemptHistoryAdmitsOnFullMachine(t *testing.T) {
	policy := wingd.AdmissionPolicy{Mode: admission.ModeAuto, Scheduling: admission.AutoPolicy()}
	home, _ := fullMachineWithPolicy(t, "1,128MiB,ignore-external", &policy)
	for _, tc := range []struct {
		name        string
		samples     int
		breakLookup bool
		wantBurst   bool
	}{
		{"recorded attempts", 3, false, true},
		{"no history", 0, false, false},
		{"lookup error", 3, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStoreHostFixture(t, capacityPlan("queue", 0, "job"))
			teststore.SeedLocalAttemptHistory(t, f.Store, store.DefaultTeam, "p", "job", tc.samples)
			ref := runspec.NodeRef{RunID: runspec.RunID(f.Accepted.RunID), NodeID: "job"}
			if _, err := f.Tenant.TransitionNode(t.Context(), store.ReadyNode{Ref: ref, Actor: f.Actor}); err != nil {
				t.Fatal(err)
			}
			award, err := f.Tenant.ReconcileNode(t.Context(), store.ReconcileRequest{Ref: ref, Actor: f.Actor, Policy: runstate.SourceNone})
			if err != nil || award.Kind != runstate.Execute {
				t.Fatalf("award = %+v, %v", award, err)
			}
			if tc.breakLookup {
				if _, err := teststore.Exec(t.Context(), f.Store, "UPDATE node_attempts SET started_at=-9000000000000000000,finished_at=9000000000000000000 WHERE run_id LIKE 'history-%'"); err != nil {
					t.Fatal(err)
				}
				// safety: the malformed history must fail the aggregate, not the start permit.
				if _, _, err := f.Tenant.RecentLocalAttemptHistory(t.Context(), f.Accepted.RunID, string(ref.NodeID)); err == nil {
					t.Fatal("fixture did not break the history lookup")
				}
			}
			handler := controller.New(f.Store, nil).Handler()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ctx := localhostwire.WithLocalSocketPeer(r.Context(), localhostwire.LocalPeerIdentity{GOOS: "linux", UID: new(uint32(1000))})
				handler.ServeHTTP(w, r.WithContext(localhostwire.WithLocalBurstHistory(ctx)))
			}))
			defer server.Close()
			host, err := client.NewNodeHostClient(client.EngineOptions{
				URL:    server.URL,
				Bearer: func(context.Context) (string, error) { return string(award.Bearer), nil },
			}, f.Accepted.RunID, string(ref.NodeID))
			if err != nil {
				t.Fatal(err)
			}
			defer host.Close()
			input := NodeInput{
				Accepted:   f.Accepted,
				NodeID:     string(ref.NodeID),
				Generation: award.Node.Generation,
				Execution:  award.Node.Execution,
				Authority:  ClaimAuthority{Holder: award.Node.ClaimedBy, CapabilityPrefix: award.Node.CapabilityPrefix},
			}
			input.Execution.Cores = 1
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			ctx, queued := context.WithCancelCause(ctx)
			defer queued(nil)
			errQueued := errors.New("job queued on the full machine")
			machine := MachineAdmission(home, "v1.0.0")
			machine.Queued = func(context.Context, runspec.NodeRef, wingwire.Queued) { queued(errQueued) }
			executed := false
			err = ComposeStartGate(host, machine, true).admitClaim(ctx, input, nil, func(context.Context) error {
				executed = true
				return nil
			}, nil)
			if tc.wantBurst {
				if err != nil || !executed {
					t.Fatalf("burst ran = %t, error = %v", executed, err)
				}
			} else if !errors.Is(err, errQueued) || executed {
				t.Fatalf("unprofiled job ran = %t, error = %v", executed, err)
			}
		})
	}
}
