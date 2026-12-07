package store_test

import (
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

var validationCases = []struct{ name, want string }{
	{"different", "differs from its accepted declaration"},
	{"added", "undeclared topology"},
	{"missing", "has no persisted row"},
}

func TestAcceptedPlanWriterChecksPersistedRows(t *testing.T) {
	for _, dialect := range []string{"sqlite", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			if dialect == "postgres" {
				storetest.PostgresURL(t)
			}
			for _, tc := range validationCases {
				t.Run(tc.name, func(t *testing.T) {
					s := tracedPlanStore(t, dialect, &store.StatementTrace{})
					tenant, request, err := storePlanSealRequestFor(t.Context(), s, "plan-writer", false, nil)
					if err != nil {
						t.Fatal(err)
					}
					var body string
					switch tc.name {
					case "different":
						body = `UPDATE nodes SET spec_json=CAST('{"id":"alpha","steps":[{"id":"changed"}]}' AS BLOB) WHERE team=NEW.team AND run_id=NEW.run_id AND node_id=NEW.node_id;`
						if dialect == "postgres" {
							body = strings.Replace(body, " AS BLOB)", " AS bytea)", 1)
						}
					case "added":
						body = `INSERT INTO nodes(team,run_id,node_id,status,spec_json,spec_hash,execution_json) VALUES (NEW.team,NEW.run_id,'unexpected','pending',NEW.spec_json,NEW.spec_hash,NEW.execution_json);`
					case "missing":
						body = `DELETE FROM nodes WHERE team=NEW.team AND run_id=NEW.run_id AND node_id=NEW.node_id;`
					}
					trigger := `CREATE TRIGGER prove_write_time_comparison AFTER INSERT ON nodes WHEN NEW.node_id='alpha' BEGIN ` + body + ` END`
					if dialect == "postgres" {
						if _, err := s.DB().ExecContext(t.Context(), `CREATE FUNCTION prove_write_time_comparison() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN `+body+` RETURN NEW; END $$`); err != nil {
							t.Fatal(err)
						}
						trigger = `CREATE TRIGGER prove_write_time_comparison AFTER INSERT ON nodes FOR EACH ROW WHEN (NEW.node_id='alpha') EXECUTE FUNCTION prove_write_time_comparison()`
					}
					if _, err := s.DB().ExecContext(t.Context(), trigger); err != nil {
						t.Fatal(err)
					}
					if err := tenant.WritePlanWithoutSettlementForTest(t.Context(), request); err == nil || !strings.Contains(err.Error(), tc.want) {
						t.Fatalf("acceptance = %v, want %q", err, tc.want)
					}
					snapshot, err := tenant.ReadSnapshot(t.Context(), request.RunID)
					if err != nil || snapshot.Run.Spec != nil || len(snapshot.Nodes) != 0 {
						t.Fatalf("acceptance did not roll back: %v", err)
					}
				})
			}
		})
	}
}

func TestExpansionWriterChecksIntendedRows(t *testing.T) {
	for _, dialect := range []string{"sqlite", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			if dialect == "postgres" {
				storetest.PostgresURL(t)
			}
			for _, tc := range validationCases {
				t.Run(tc.name, func(t *testing.T) {
					s := tracedPlanStore(t, dialect, &store.StatementTrace{})
					tenant, request, err := storePlanSealRequestFor(t.Context(), s, "expansion-writer", false, func(_ *store.IntakeRequest, plan *nodewire.PlanDoc) {
						plan.Jobs = []nodewire.JobSpec{{ID: "alpha", Steps: []nodewire.StepSpec{{ID: "body"}}, Closures: nodewire.ClosureSpec{Generate: []string{"group"}}}}
					})
					if err != nil {
						t.Fatal(err)
					}
					if _, err := tenant.AcceptPlan(t.Context(), request); err != nil {
						t.Fatal(err)
					}
					if _, err := s.DB().ExecContext(t.Context(), storetest.Rebind(s, `UPDATE nodes SET status='done',outcome='success',finished_at=1,generation=1 WHERE team=? AND run_id=?`), tenant.Team(), request.RunID); err != nil {
						t.Fatal(err)
					}
					expansion := store.ExpansionSubmission{
						Source: runspec.NodeRef{RunID: runspec.RunID(request.RunID), NodeID: "alpha"}, SourceGeneration: 1,
						Registration: runspec.SecretRegistration{Version: 1}, Body: []byte(`{"jobs":[{"id":"generated","steps":[{"id":"body"}],"groups":["group"],"deps":["alpha"]}]}`),
					}
					err = tenant.WriteExpansionWithRowsForTest(t.Context(), expansion, func(jobs []nodewire.JobSpec) []nodewire.JobSpec {
						switch tc.name {
						case "different":
							jobs[0].Steps = []nodewire.StepSpec{{ID: "changed"}}
						case "added":
							extra := jobs[0]
							extra.ID = "unexpected"
							jobs = append(jobs, extra)
						case "missing":
							jobs = nil
						}
						return jobs
					})
					if err == nil || !strings.Contains(err.Error(), tc.want) {
						t.Fatalf("expansion = %v, want %q", err, tc.want)
					}
					snapshot, err := tenant.ReadSnapshot(t.Context(), request.RunID)
					if err != nil || len(snapshot.Nodes) != 1 || len(snapshot.Expansions) != 0 {
						t.Fatalf("expansion did not roll back: %v", err)
					}
				})
			}
		})
	}
}
