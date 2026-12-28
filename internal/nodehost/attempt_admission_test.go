package nodehost

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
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
		name      string
		samples   int
		outcome   string
		reason    string
		change    string
		wantBurst bool
	}{
		{name: "success", samples: 3, wantBurst: true},
		{name: "skip if", samples: 3, outcome: "skipped", reason: "skip_if", wantBurst: true},
		{name: "mixed success and skip if", samples: 3, outcome: "skipped", reason: "skip_if", change: "UPDATE nodes SET outcome='success' WHERE run_id='history-p-0'; UPDATE node_attempts SET outcome='success',failure_reason='' WHERE run_id='history-p-0'", wantBurst: true},
		{name: "long success among skips", samples: 4, outcome: "skipped", reason: "skip_if", change: "UPDATE nodes SET outcome='success' WHERE run_id='history-p-0'; UPDATE node_attempts SET outcome='success',failure_reason='',finished_at=started_at+31000000000 WHERE run_id='history-p-0'"},
		{name: "early memo hit", samples: 3, outcome: "memoized"},
		{name: "memo hit after an early miss", samples: 3, outcome: "memoized", change: "UPDATE node_attempts SET finished_at=started_at+20000000000"},
		{name: "upstream skipped", samples: 3, outcome: "skipped", reason: "upstream_skipped"},
		{name: "parent did not fail", samples: 3, outcome: "skipped", reason: "parent_did_not_fail"},
		{name: "upstream failed", samples: 3, outcome: "cancelled", reason: "upstream_failed"},
		{name: "admission skip", samples: 3, outcome: "skipped"},
		{name: "approval bypass without an attempt", samples: 3, outcome: "skipped", reason: "skip_if", change: "DELETE FROM node_attempts; UPDATE nodes SET attempt=0"},
		{name: "failed", samples: 3, outcome: "failed"},
		{name: "retried", samples: 3, outcome: "skipped", reason: "skip_if", change: "UPDATE nodes SET attempt=2"},
		{name: "non-local executor", samples: 3, outcome: "skipped", reason: "skip_if", change: "UPDATE node_attempts SET executor_kind='runner'"},
		{name: "non-local location", samples: 3, outcome: "skipped", reason: "skip_if", change: "UPDATE node_attempts SET executor_location='self-hosted'"},
		{name: "published intake", samples: 3, outcome: "skipped", reason: "skip_if", change: "UPDATE runs SET intake_mode='publish' WHERE id LIKE 'history-%'"},
		{name: "no history"},
		{name: "lookup error", samples: 3, change: "UPDATE node_attempts SET started_at=-9000000000000000000,finished_at=9000000000000000000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStoreHostFixture(t, capacityPlan("queue", 0, "job"))
			teststore.SeedLocalAttemptHistory(t, f.Store, store.DefaultTeam, "p", "job", tc.samples)
			if tc.outcome != "" {
				if _, err := teststore.Exec(t.Context(), f.Store, "UPDATE nodes SET outcome=?,failure_reason=? WHERE run_id LIKE 'history-%'", tc.outcome, tc.reason); err != nil {
					t.Fatal(err)
				}
				if _, err := teststore.Exec(t.Context(), f.Store, "UPDATE node_attempts SET outcome=?,failure_reason=?", tc.outcome, tc.reason); err != nil {
					t.Fatal(err)
				}
			}
			for query := range strings.SplitSeq(tc.change, "; ") {
				if query != "" {
					if _, err := teststore.Exec(t.Context(), f.Store, query); err != nil {
						t.Fatal(err)
					}
				}
			}
			ref := runspec.NodeRef{RunID: runspec.RunID(f.Accepted.RunID), NodeID: "job"}
			if _, err := f.Tenant.TransitionNode(t.Context(), store.ReadyNode{Ref: ref, Actor: f.Actor}); err != nil {
				t.Fatal(err)
			}
			award, err := f.Tenant.ReconcileNode(t.Context(), store.ReconcileRequest{Ref: ref, Actor: f.Actor, Policy: runstate.SourceNone})
			if err != nil || award.Kind != runstate.Execute {
				t.Fatalf("award = %+v, %v", award, err)
			}
			if tc.name == "lookup error" {
				if _, _, err := f.Tenant.RecentLocalAttemptHistory(t.Context(), f.Accepted.RunID, string(ref.NodeID)); err == nil {
					t.Fatal("fixture did not break the history lookup")
				}
			}
			handler := controller.New(f.Store, nil).Handler()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ctx := localhostwire.WithLocalSocketPeer(r.Context(), localhostwire.LocalPeerIdentity{GOOS: "linux", UID: new(uint32(1000))})
				handler.ServeHTTP(w, r.WithContext(localhostwire.WithLocalBurstHistory(ctx, time.Minute)))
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
