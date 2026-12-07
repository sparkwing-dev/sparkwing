package client

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func TestCompactStartupRequiresStoredRoot(t *testing.T) {
	identity := localhostwire.AcceptedIdentity{RunID: "run", RequestHash: "request", SpecHash: "spec", PlanHash: "plan", Generation: 7}
	client := LocalHostClient{run: "run", accepted: &heldAccepted{identity: identity, compactRoot: "accepted-root", spec: &runspec.Spec{Hash: "spec"}, plan: []byte(`{"jobs":[{"id":"job"}]}`), request: runspec.SealedRequest{Hash: "request"}}}
	for _, root := range []runspec.Hash{"accepted-root", "other-root", ""} {
		got := heldRead{accepted: identity.Format(), acceptedOmitted: identity.Format(), acceptedGeneration: 7, compactRoot: root}
		snapshot := runstate.RunSnapshot{Run: runstate.RunRow{Execution: runstate.Execution{ID: "run", PlanHash: "plan", Request: runspec.SealedRequest{Hash: "request"}}}}
		err := client.acceptNodeSnapshot(&snapshot, &got)
		switch root {
		case "accepted-root":
			if err != nil {
				t.Fatal(err)
			}
		case "":
			var failure *apierr.Error
			if !errors.As(err, &failure) || failure.Code != hosterr.Unavailable {
				t.Fatalf("missing root: %v", err)
			}
		default:
			if err == nil || !strings.Contains(err.Error(), "stored root") {
				t.Fatalf("wrong root: %v", err)
			}
		}
	}
}

func TestCompactStartupUsesHeldProjectionWhenFullSnapshotIsRequired(t *testing.T) {
	spec := &runspec.Spec{Hash: "accepted-spec", PlanHash: "accepted-plan"}
	plan := []byte(`{"jobs":[{"id":"job"}]}`)
	client := LocalHostClient{run: "run", accepted: &heldAccepted{
		compactRoot: "accepted-root", plan: plan, spec: spec,
		identity: localhostwire.AcceptedIdentity{SpecHash: "accepted-spec", PlanHash: "accepted-plan", Generation: 7},
	}}
	snapshot := runstate.RunSnapshot{Run: runstate.RunRow{Execution: runstate.Execution{
		ID: "run", Spec: spec, PlanHash: "accepted-plan", Plan: []byte(`{"jobs":[{"id":"job"},{"id":"other"}]}`),
	}}}
	if err := client.acceptNodeSnapshot(&snapshot, &heldRead{compactRoot: "accepted-root", acceptedGeneration: 7}); err != nil {
		t.Fatal(err)
	}
	if string(snapshot.Run.Plan) != string(plan) {
		t.Fatal("startup did not retain its sealed job projection")
	}
}

func TestSeedCompactAcceptedVerifiesJobSeal(t *testing.T) {
	request := runspec.SealedRequest{Version: 1, RunID: "run", Hash: "request", Request: runspec.Request{Team: "team"}}
	spec := runspec.Spec{Version: 1, Hash: "spec", PlanHash: "plan", Request: request}
	spec.Resolved.SecretRegistration.Version = 1
	spec.Resolved.Settings.Jobs = map[string]runspec.JobExecutionSettings{"job": {}}
	job := nodewire.JobSpec{ID: "job"}
	plan := nodewire.PlanDoc{Jobs: []nodewire.JobSpec{job}}
	shared, err := runspec.CanonicalHash(runspec.JobSealShared(spec, plan, nil))
	if err != nil {
		t.Fatal(err)
	}
	digest, err := runspec.HostedJobDigest("run", shared, job, runspec.JobExecutionSettings{})
	if err != nil {
		t.Fatal(err)
	}
	_, proofs, err := runspec.BuildHostedJobSeals([]runspec.Hash{digest})
	if err != nil {
		t.Fatal(err)
	}
	for _, tamper := range []bool{false, true} {
		if tamper {
			plan.Jobs[0].Steps = []nodewire.StepSpec{{ID: "changed"}}
		}
		body, err := json.Marshal(plan)
		if err != nil {
			t.Fatal(err)
		}
		client := LocalHostClient{run: "run", node: "job"}
		err = client.SeedCompactAccepted(request, controllerwire.PlanAccepted{Spec: spec, Plan: body, PlanHash: "plan", AcceptedGeneration: 1, JobSeal: &proofs[0]})
		if (err != nil) != tamper {
			t.Fatalf("tamper=%t: %v", tamper, err)
		}
	}
}

func TestCompactFullSnapshotChecksAcceptance(t *testing.T) {
	request := runspec.SealedRequest{Hash: "request"}
	spec := runspec.Spec{Hash: "spec"}
	id := localhostwire.AcceptedIdentity{RunID: "run", RequestHash: "request", SpecHash: "spec", PlanHash: "plan", Generation: 7}
	for _, name := range []string{"generation", "missing generation", "missing plan", "null plan", "spec hash", "plan hash", "request"} {
		t.Run(name, func(t *testing.T) {
			snap := runstate.RunSnapshot{Run: runstate.RunRow{Execution: runstate.Execution{ID: "run", Request: request, Spec: &spec, PlanHash: "plan", Plan: []byte(`{"jobs":[]}`)}}}
			held := heldRead{compactRoot: "root", acceptedGeneration: 7}
			switch name {
			case "generation":
				held.acceptedGeneration++
			case "missing generation":
				held.acceptedGeneration = 0
			case "missing plan":
				snap.Run.Plan = nil
			case "null plan":
				snap.Run.Plan = []byte("null")
			case "spec hash":
				snap.Run.Spec = &runspec.Spec{Hash: "other"}
			case "plan hash":
				snap.Run.PlanHash = "other"
			case "request":
				snap.Run.Request.Hash = "other"
			}
			c := LocalHostClient{run: "run", accepted: &heldAccepted{compactRoot: "root", identity: id, request: request}}
			if c.acceptNodeSnapshot(&snap, &held) == nil {
				t.Fatal("compact fallback accepted inconsistent documents")
			}
		})
	}
}
