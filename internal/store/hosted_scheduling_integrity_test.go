package store_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func TestPostgresHostedSchedulingValidationSwitch(t *testing.T) {
	storetest.PostgresURL(t)
	for _, scenario := range []struct {
		name, node, mutation, want string
		full                       bool
	}{
		{"touched", "barrier", "declaration", "stored scheduling facts", false},
		{"unrelated", "leaf-0000", "declaration", "", false},
		{"default unrelated", "leaf-0000", "declaration", "differs from its accepted declaration", true},
		{"full paired edit", "barrier", "paired", "differs from its accepted declaration", true},
		{"full added row", "extra", "added", "undeclared topology", true},
		{"full missing row", "leaf-0000", "missing", "has no persisted row", true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			mode := ""
			if !scenario.full {
				mode = "1"
			}
			t.Setenv("SPARKWING_BOUNDED_SCHEDULING", mode)
			trace := &store.StatementTrace{}
			st := tracedPlanStore(t, "controller", trace)
			ctx := t.Context()
			tenant, run := tracePlanAcceptance(t, st, trace, 2)
			operator, err := acceptanceBootstrap(ctx, st)
			if err != nil {
				t.Fatal(err)
			}
			authority := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: operator.Capability.Prefix}
			launcher, err := st.AsOperator().ProvisionCapability(ctx, capability.ProvisionSpec{
				Kind: capability.ProvisionService, Authority: &authority, RegistrationID: "service:integrity-launcher",
				Subject: capability.Subject{Kind: capability.SubjectService, ID: "integrity-launcher"}, Binding: capability.Binding{Kind: capability.BindingNone},
				Grants: []capability.Grant{capability.ClaimsLaunch}, Metered: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			job := nodewire.JobSpec{ID: scenario.node, Steps: []nodewire.StepSpec{{ID: "altered"}}}
			raw, err := json.Marshal(job)
			if err != nil {
				t.Fatal(err)
			}
			hash, err := runspec.CanonicalHash(job)
			if err != nil {
				t.Fatal(err)
			}
			var query string
			var args []any
			switch scenario.mutation {
			case "declaration":
				query, args = `UPDATE nodes SET spec_json=$4 WHERE team=$1 AND run_id=$2 AND node_id=$3`, []any{tenant.Team(), run, scenario.node, raw}
			case "paired":
				query, args = `UPDATE nodes SET spec_json=$4,spec_hash=$5 WHERE team=$1 AND run_id=$2 AND node_id=$3`, []any{tenant.Team(), run, scenario.node, raw, hash}
			case "missing":
				query, args = `DELETE FROM nodes WHERE team=$1 AND run_id=$2 AND node_id=$3`, []any{tenant.Team(), run, scenario.node}
			case "added":
				query, args = `INSERT INTO nodes(team,run_id,node_id,status,ready_at,spec_json,spec_hash,execution_json)
 VALUES ($1,$2,$3,'pending',1,$4,$5,$6)`, []any{tenant.Team(), run, scenario.node, raw, hash, []byte("{}")}
			}
			result, err := st.DB().ExecContext(ctx, query, args...)
			if err != nil {
				t.Fatal(err)
			}
			if rows, err := result.RowsAffected(); err != nil || rows != 1 {
				t.Fatalf("mutated %d rows: %v", rows, err)
			}
			_, err = st.AsOperator().ClaimUnit(ctx, store.UnitDemand{
				CapabilityPrefix: launcher.Capability.Prefix,
				Target:           &store.UnitRef{Kind: capability.UnitNode, RunID: runspec.RunID(run), NodeID: "barrier"},
			})
			if scenario.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				if err == nil || !strings.Contains(err.Error(), scenario.want) {
					t.Fatalf("claim error = %v, want %q", err, scenario.want)
				}
				row, err := tenant.ReadNode(ctx, runspec.NodeRef{RunID: runspec.RunID(run), NodeID: "barrier"})
				if err != nil || row.ClaimedBy != "" || row.Generation != 0 {
					t.Fatalf("failed claim altered the job fence: holder=%q generation=%d, %v", row.ClaimedBy, row.Generation, err)
				}
			}
		})
	}
}

func TestPostgresTouchedSchedulingDeclarationOnStartAndReport(t *testing.T) {
	storetest.PostgresURL(t)
	for _, route := range []string{"start", "report"} {
		t.Run(route, func(t *testing.T) {
			t.Setenv("SPARKWING_BOUNDED_SCHEDULING", "1")
			t.Setenv("SPARKWING_COMPACT_EXCHANGE", "1")
			s := tracedPlanStore(t, "controller", &store.StatementTrace{})
			tenant, ref, claim := compactExchangeFixture(t, s, 2)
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
			binding := runstate.CapacityBinding{RunID: string(ref.RunID), NodeID: string(ref.NodeID), Generation: int64(actor.Generation)}
			if got, err := tenant.MayStart(ctx, binding, actor); err != nil || got.Kind != runstate.AcquireGranted {
				t.Fatalf("capacity: %+v, %v", got, err)
			}
			start := store.StartNode{Ref: ref, Actor: actor, SourceAttempt: new(runspec.AttemptOrdinal(0))}
			var command store.NodeCommand = start
			if route == "report" {
				started, err := tenant.TransitionNode(ctx, start)
				if err != nil {
					t.Fatal(err)
				}
				command = store.ReportNode{Ref: ref, Actor: actor, SourceAttempt: &started.Attempt, Outcome: runstate.NodeSuccess, Result: &runstate.NodeResult{Outcome: runstate.NodeSuccess}}
			}
			before, err := tenant.ReadNode(ctx, ref)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.DB().ExecContext(ctx, `UPDATE nodes SET spec_json=$1 WHERE team=$2 AND run_id=$3 AND node_id=$4`, []byte(`{"id":"barrier","steps":[{"id":"changed"}]}`), tenant.Team(), ref.RunID, ref.NodeID); err != nil {
				t.Fatal(err)
			}
			if _, err := tenant.TransitionNode(ctx, command); err == nil || !strings.Contains(err.Error(), "stored scheduling facts") {
				t.Fatalf("%s error = %v", route, err)
			}
			after, err := tenant.ReadNode(ctx, ref)
			if err != nil || after.StateSeq != before.StateSeq || after.Status != before.Status {
				t.Fatalf("refused %s changed the node state: %+v, %v", route, after, err)
			}
		})
	}
}
