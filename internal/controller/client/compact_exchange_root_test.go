package client

import (
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

func TestCompactStartupRequiresStoredRoot(t *testing.T) {
	for _, got := range []heldRead{
		{compactRoot: "accepted-root"},
		{acceptedOmitted: "identity"},
		{acceptedOmitted: "identity", compactRoot: "other-root"},
	} {
		client := LocalHostClient{run: "run", accepted: &heldAccepted{compactRoot: "accepted-root"}}
		snapshot := runstate.RunSnapshot{Run: runstate.RunRow{Execution: runstate.Execution{ID: "run"}}}
		err := client.acceptNodeSnapshot(&snapshot, &got)
		if err == nil || !strings.Contains(err.Error(), "stored root") {
			t.Fatalf("startup root check accepted %v: %v", got, err)
		}
	}
}

func TestCompactStartupUsesHeldProjectionWhenFullSnapshotIsRequired(t *testing.T) {
	spec := &runspec.Spec{Hash: "accepted-spec", PlanHash: "accepted-plan"}
	plan := []byte(`{"jobs":[{"id":"job"}]}`)
	client := LocalHostClient{run: "run", accepted: &heldAccepted{
		compactRoot: "accepted-root", plan: plan, spec: spec,
		identity: localhostwire.AcceptedIdentity{SpecHash: "accepted-spec", PlanHash: "accepted-plan"},
	}}
	snapshot := runstate.RunSnapshot{Run: runstate.RunRow{Execution: runstate.Execution{
		ID: "run", Spec: spec, PlanHash: "accepted-plan", Plan: []byte(`{"jobs":[{"id":"job"},{"id":"other"}]}`),
	}}}
	if err := client.acceptNodeSnapshot(&snapshot, &heldRead{compactRoot: "accepted-root"}); err != nil {
		t.Fatal(err)
	}
	if string(snapshot.Run.Plan) != string(plan) {
		t.Fatal("startup did not retain its sealed job projection")
	}
}
