package store_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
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
		{"full unrelated", "leaf-0000", "declaration", "differs from its accepted declaration", true},
		{"full paired edit", "barrier", "paired", "differs from its accepted declaration", true},
		{"full added row", "extra", "added", "undeclared topology", true},
		{"full missing row", "leaf-0000", "missing", "has no persisted row", true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			mode := ""
			if scenario.full {
				mode = "1"
			}
			t.Setenv("SPARKWING_FULL_SCHEDULING_VALIDATION", mode)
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
