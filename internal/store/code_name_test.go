package store_test

import (
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
)

func assertCodeName(t *testing.T, tenant *store.Tenant, runID, name, unknown string) {
	t.Helper()
	run, err := tenant.GetRun(t.Context(), runID)
	if err != nil || run.CodeName != name || run.CodeNameUnknown != unknown {
		t.Fatalf("GetRun code = %q, %q, %v", run.CodeName, run.CodeNameUnknown, err)
	}
}

func TestAcceptPlanCopiesTheSealedCodeName(t *testing.T) {
	name := "code-" + strings.Repeat("a", 64)
	for label, tt := range map[string]struct {
		code          *runspec.CodeName
		name, unknown string
	}{
		"name":    {code: &runspec.CodeName{Name: name, Measure: "a/b/c/d"}, name: name},
		"unknown": {code: &runspec.CodeName{Unknown: "why"}, unknown: "why"},
		"none":    {unknown: runspec.CodeBeforeNaming},
	} {
		t.Run(label, func(t *testing.T) {
			st := storetest.NewSQLite(t).Open(t)
			tenant, plan, err := storePlanSealRequest(t.Context(), st)
			if err != nil {
				t.Fatal(err)
			}
			assertCodeName(t, tenant, plan.RunID, "", "")
			plan.Seal.Resolved.Code = tt.code
			if _, err := tenant.AcceptPlan(t.Context(), plan); err != nil {
				t.Fatal(err)
			}
			assertCodeName(t, tenant, plan.RunID, tt.name, tt.unknown)
			if _, err := st.DB().ExecContext(t.Context(), `UPDATE nodes SET status='done',outcome='success',finished_at=1`); err != nil {
				t.Fatal(err)
			}
			if _, err := tenant.TransitionRun(t.Context(), runstate.RunTransition{RunID: runspec.RunID(plan.RunID), To: runstate.RunFailed, Cause: runstate.RunFinish, Actor: plan.Actor, Reason: "plan_failed"}); err != nil {
				t.Fatal(err)
			}
			assertCodeName(t, tenant, plan.RunID, tt.name, tt.unknown)
		})
	}
}

func TestRunFinishedBeforeAcceptanceSaysItsCodeWasNeverNamed(t *testing.T) {
	st := storetest.NewSQLite(t).Open(t)
	tenant, plan, err := storePlanSealRequest(t.Context(), st)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tenant.TransitionRun(t.Context(), runstate.RunTransition{RunID: runspec.RunID(plan.RunID), To: runstate.RunFailed, Cause: runstate.RunFinish, Actor: plan.Actor, Reason: "plan_failed"}); err != nil {
		t.Fatal(err)
	}
	run, err := tenant.GetRun(t.Context(), plan.RunID)
	if err != nil || run.Status != "failed" {
		t.Fatalf("run %+v, %v", run, err)
	}
	assertCodeName(t, tenant, plan.RunID, "", runspec.CodeEndedEarly)
}

func TestSchema59UpgradeGivesSettledRunsACodeReason(t *testing.T) {
	bothDialects(t, func(t *testing.T, target *storetest.Target) {
		st := target.Open(t)
		for i, run := range []struct {
			id, status       string
			sealed, finished bool
		}{{"queued", "pending", false, false}, {"running", "running", true, false}, {"finished", "success", true, true}, {"early", "failed", false, true}} {
			var sealedAt, spec, plan, finished any
			hash := ""
			if run.sealed {
				sealedAt, spec, plan, hash = int64(1), []byte(`{}`), []byte(`{}`), "sealed"
			}
			if run.finished {
				finished = int64(2)
			}
			if _, err := st.DB().ExecContext(t.Context(), storetest.Rebind(st, `INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,log_retention_class,log_retention_days,sealed_at,spec_json,spec_hash,plan_json,plan_hash,finished_at)
VALUES ('default',?,?,'fixture',?,?,'fixture',1,'gh:1','host','execute','fixture',1,'r30',30,?,?,?,?,?,?)`),
				run.id, i+1, run.status, []byte(`{}`), sealedAt, spec, hash, plan, hash, finished); err != nil {
				t.Fatal(err)
			}
		}
		store.RewindToSchema59ForTest(t, st)
		if _, err := st.DB().ExecContext(t.Context(), storetest.Rebind(st, `UPDATE sparkwing_schema_version SET version=?, baseline_digest=?`), 59, store.SchemaDigestForTest(59)); err != nil {
			t.Fatal(err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
		upgraded := target.Open(t)
		tenant, err := upgraded.ForTeam(t.Context(), store.DefaultTeam)
		if err != nil {
			t.Fatal(err)
		}
		const sealedBefore = "the run's plan was sealed before code was named"
		for id, unknown := range map[string]string{"queued": "", "running": sealedBefore, "finished": sealedBefore, "early": "the run ended before its code was named"} {
			run, err := tenant.GetRun(t.Context(), id)
			if err != nil {
				t.Fatalf("%s: %v", id, err)
			}
			if run.CodeName != "" || run.CodeNameUnknown != unknown {
				t.Errorf("%s: %q, %q", id, run.CodeName, run.CodeNameUnknown)
			}
		}
		fresh := storetest.New(t).Open(t)
		if upgraded.Dialect() == store.DialectPostgres {
			fresh = storetest.NewPostgres(t).Open(t)
		}
		if a, b := schemaShape(t, upgraded), schemaShape(t, fresh); a != b {
			t.Fatalf("schema upgrade differs: %s", shapeDiff(a, b))
		}
	})
}
