package store

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/settings"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func jobNamesFixture(ids ...string) []nodewire.JobSpec {
	var jobs []nodewire.JobSpec
	for _, id := range ids {
		jobs = append(jobs, nodewire.JobSpec{ID: id, Steps: []nodewire.StepSpec{{ID: "step"}}})
	}
	return jobs
}

func TestExpansionKeepsAcceptedJobNames(t *testing.T) {
	long := strings.Repeat("a", 256)
	for _, tc := range []struct {
		name     string
		accepted []string
		job      string
		refusal  string
	}{
		{"names that differ by case", []string{"Build", "build"}, "innocent", ""},
		{"a name over the limit", []string{long}, "innocent", ""},
		{"a new name that collides", []string{"Build"}, "build", `job IDs "Build" and "build" differ only by letter case`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tenant, request := successfulExpansionFixture(t)
			var plan nodewire.PlanDoc
			if err := json.Unmarshal([]byte(`{"jobs":[{"id":"job","steps":[{"id":"step"}],"closures":{"generate":["group"]}}]}`), &plan); err != nil {
				t.Fatal(err)
			}
			for _, job := range jobNamesFixture(tc.accepted...) {
				plan.Jobs = append(plan.Jobs, job)
				raw, err := json.Marshal(job)
				if err != nil {
					t.Fatal(err)
				}
				rewriteSchemaExec(t, tenant.s.db, `INSERT INTO nodes(team,run_id,node_id,spec_json,spec_hash,status,execution_json) SELECT team,run_id,?,?,'hash','pending',execution_json FROM nodes WHERE run_id='run' AND node_id='job'`, job.ID, raw)
			}
			raw, err := json.Marshal(plan)
			if err != nil {
				t.Fatal(err)
			}
			rewriteSchemaExec(t, tenant.s.db, `UPDATE runs SET plan_json=? WHERE id='run'`, raw)
			request.Body = []byte(`{"jobs":[{"id":"` + tc.job + `","steps":[{"id":"step"}],"groups":["group"]}]}`)
			accepted, err := tenant.AcceptExpansion(t.Context(), request)
			if tc.refusal == "" {
				if err != nil || len(accepted.Nodes) != 1 || string(accepted.Nodes[0].Ref.NodeID) != tc.job {
					t.Fatalf("accepted=%+v error=%v", accepted, err)
				}
				return
			}
			var failure *apierr.Error
			if !errors.As(err, &failure) || failure.Code != apierr.PlanInvalid || !strings.Contains(failure.Message, tc.refusal) {
				t.Fatalf("error=%v, want %q", err, tc.refusal)
			}
		})
	}
}

func TestExpansionReplayKeepsAcceptedJobNames(t *testing.T) {
	tenant, request := successfulExpansionFixture(t)
	names := map[string]string{"one": "Build", "two": "build", "three": strings.Repeat("a", 256)}
	body := func(id string) string { return `{"id":"` + id + `","groups":["group"],"steps":[{"id":"step"}]}` }
	request.Body = []byte(`{"jobs":[` + body("one") + `,` + body("two") + `,` + body("three") + `]}`)
	if _, err := tenant.AcceptExpansion(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	snapshot, err := tenant.ReadSnapshot(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	// safety: validation refuses these names now, so rename an accepted expansion into one an older release stored.
	stored := string(snapshot.Expansions[0].Body)
	for from, to := range names {
		stored = strings.Replace(stored, `"id":"`+from+`"`, `"id":"`+to+`"`, 1)
		var job nodewire.JobSpec
		if err := json.Unmarshal([]byte(body(to)), &job); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(job)
		if err != nil {
			t.Fatal(err)
		}
		hash, err := runspec.CanonicalHash(job)
		if err != nil {
			t.Fatal(err)
		}
		rewriteSchemaExec(t, tenant.s.db, `UPDATE nodes SET node_id=?,spec_json=?,spec_hash=? WHERE run_id='run' AND node_id=?`, to, raw, string(hash), from)
	}
	digest, err := runspec.CanonicalHash(struct {
		Body         json.RawMessage
		Registration runspec.SecretRegistration
	}{json.RawMessage(stored), snapshot.Expansions[0].Registration})
	if err != nil {
		t.Fatal(err)
	}
	rewriteSchemaExec(t, tenant.s.db, `UPDATE nodes SET expansion_body=?,expansion_digest=? WHERE run_id='run' AND node_id='job'`, []byte(stored), string(digest))
	request.Body = []byte(stored)
	replay, err := tenant.AcceptExpansion(t.Context(), request)
	if err != nil || !replay.Replayed || len(replay.Nodes) != len(names) {
		t.Fatalf("replay=%+v error=%v", replay, err)
	}
}

func namedPlanFixture(t *testing.T, ids ...string) (*Tenant, PlanAcceptance) {
	t.Helper()
	tenant, request, _ := planFixture(t, runspec.DispatchHost)
	plan := nodewire.PlanDoc{Jobs: jobNamesFixture(ids...)}
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	request.Seal.Plan = raw
	request.Seal.Resolved.Settings, err = settings.ResolvePlan(settings.PlanInputs{Request: request.Seal.Request, Declarations: request.Seal.Declarations, Plan: plan})
	if err != nil {
		t.Fatal(err)
	}
	return tenant, request
}

// safety: validation refuses some names now, so this writes the seal an older release stored.
func sealOlderPlan(t *testing.T, tenant *Tenant, request PlanAcceptance) runspec.Spec {
	t.Helper()
	var sealed runspec.Spec
	if err := tenant.s.inTx(t.Context(), func(tx *storeTx) error {
		input := request.Seal
		input.Now = tx.now(t.Context())
		if err := validateResolvedIntake(&input); err != nil {
			return err
		}
		var err error
		if sealed, err = runspec.SealSpec(input); err != nil {
			return err
		}
		return writeAcceptedPlanTx(t.Context(), tx, tenant.team, request.RunID, sealed, input.Plan, 1)
	}); err != nil {
		t.Fatal(err)
	}
	return sealed
}

func TestPlanSealReplayKeepsAcceptedJobNames(t *testing.T) {
	tenant, request := namedPlanFixture(t, "Build", "build", strings.Repeat("a", 256))
	var failure *apierr.Error
	if _, err := tenant.AcceptPlan(t.Context(), request); !errors.As(err, &failure) || failure.Code != apierr.PlanInvalid {
		t.Fatalf("new plan error=%v, want plan_invalid", err)
	}
	sealed := sealOlderPlan(t, tenant, request)
	replay, err := tenant.AcceptPlan(t.Context(), request)
	if err != nil || !replay.Replayed || replay.Spec.Hash != sealed.Hash {
		t.Fatalf("replay=%+v error=%v", replay, err)
	}
}

func TestRetryRefusesOlderRunJobNames(t *testing.T) {
	for _, tc := range []struct {
		name    string
		jobs    []string
		refusal string
	}{
		{"names that fit", []string{"build", "test"}, ""},
		{"names that differ by case", []string{"Build", "build"}, `job IDs "Build" and "build" differ only by letter case`},
		{"a name over the limit", []string{strings.Repeat("a", 256)}, "takes 256 bytes as a log directory name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tenant, request := namedPlanFixture(t, tc.jobs...)
			sealOlderPlan(t, tenant, request)
			retry, err := tenant.AdmitRun(t.Context(), IntakeRequest{Authority: request.Seal.Request.AuthorityRef, Request: runspec.Request{Pipeline: "p", Lineage: runspec.Lineage{RetryOf: request.RunID}}})
			if tc.refusal == "" {
				if err != nil || retry.RunID == "" || retry.RunID == request.RunID {
					t.Fatalf("retry=%+v error=%v", retry, err)
				}
				return
			}
			var failure *apierr.Error
			if !errors.As(err, &failure) || failure.Code != apierr.PlanInvalid || !strings.Contains(failure.Message, tc.refusal) {
				t.Fatalf("error=%v, want %q", err, tc.refusal)
			}
		})
	}
}
