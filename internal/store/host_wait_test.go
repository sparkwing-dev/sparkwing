package store

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/settings"
	"github.com/sparkwing-dev/sparkwing/pkg/match"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func TestRunViewExplainsLocalJobItsHostCannotExecute(t *testing.T) {
	view := localHostWaitView(t, []string{"host=laptop"})
	details := jobDetails(view)
	reason := details["elsewhere"]
	if details["here"] != waitingToBeClaimed || !strings.Contains(reason, "requires runner labels host=mybox") || !strings.Contains(reason, "host=laptop") || !strings.Contains(reason, "runner.labels") {
		t.Fatalf("job details = %+v", details)
	}
}

// A local machine whose configuration lists a job's custom label executes that job itself.
func TestLocalOwnerExecutesJobWithConfiguredMachineLabel(t *testing.T) {
	view := localHostWaitView(t, []string{"host=laptop", "host=mybox"})
	for id, detail := range jobDetails(view) {
		if detail != waitingToBeClaimed {
			t.Fatalf("configured label left %s unclaimable: %q", id, detail)
		}
	}
}

// Configured labels are preferences: they leave every granted fact of the local profile unchanged.
func TestLocalLabelsGrantNoAuthority(t *testing.T) {
	ctx := t.Context()
	tenant, _, _ := intakeFixture(t)
	s := tenant.s
	root := authorityRoot("local-owner", "a")
	root.Subject.Kind = capability.SubjectLocal
	root.Grants = []capability.Grant{capability.NodesClaim, capability.TriggersClaim}
	authorityPersist(t, s, root)
	ref := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: root.Prefix}
	read := func(labels []string) match.Profile {
		s.claimProfiles = claimProfileFake{profile: match.Profile{Labels: labels}}
		profile, err := s.AsOperator().ReadClaimProfile(ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		profile.Labels = nil
		return profile
	}
	bare, withLabels := read(nil), read([]string{"host=mybox", "pool=prod", "location=cloud", "class=cloud", "name=other", "team=b"})
	if !reflect.DeepEqual(bare, withLabels) || len(withLabels.ReservedPools) != 0 || withLabels.Class != match.ClassCoordinator || withLabels.Name != root.Subject.ID {
		t.Fatalf("labels changed authority: %+v != %+v", withLabels, bare)
	}
}

func localHostWaitView(t *testing.T, labels []string) RunView {
	t.Helper()
	ctx := t.Context()
	tenant, in, _ := intakeFixture(t)
	s := tenant.s
	root := authorityRoot("local-owner", "a")
	root.Subject.Kind = capability.SubjectLocal
	root.Grants = []capability.Grant{capability.RunsWrite, capability.NodesClaim, capability.TriggersClaim}
	authorityPersist(t, s, root)
	s.claimProfiles = claimProfileFake{profile: match.Profile{Labels: labels}}
	in.Authority = capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: root.Prefix}
	in.Request.Origin, in.Request.Dispatch = runspec.OriginLocal, runspec.DispatchHost
	in.Request.Git.Repository.Key = "git:example.com/repo"
	admitted, err := tenant.AdmitRun(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	award, err := s.AsOperator().ClaimUnit(ctx, UnitDemand{CapabilityPrefix: root.Prefix, Labels: labels, Target: &UnitRef{Kind: capability.UnitTrigger, RunID: runspec.RunID(admitted.RunID)}})
	if err != nil {
		t.Fatal(err)
	}
	actor := runstate.Actor{Kind: runstate.ActorRunHost, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: award.Award.CapabilityPrefix}, CapabilityPrefix: award.Award.CapabilityPrefix, Owner: award.Owner}
	plan := nodewire.PlanDoc{Jobs: []nodewire.JobSpec{
		{ID: "here", Inline: true, ResultStep: "run", Steps: []nodewire.StepSpec{{ID: "run"}}},
		{ID: "elsewhere", Inline: true, ResultStep: "run", Steps: []nodewire.StepSpec{{ID: "run"}}, Requires: []string{"host=mybox"}},
	}}
	declarations := runspec.CheckoutDeclarations{Version: runspec.CheckoutDeclarationsVersion}
	resolved, err := settings.ResolvePlan(settings.PlanInputs{Request: admitted.Request, Declarations: declarations, Plan: plan, Context: settings.Context{Local: true}})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tenant.AcceptPlan(ctx, PlanAcceptance{RunID: admitted.RunID, Actor: actor, Seal: runspec.SealInput{Request: admitted.Request, Declarations: declarations, Plan: body, Resolved: runspec.Resolved{Args: map[string]string{"message": "hello"}, SecretArgs: []string{}, Settings: resolved, Guards: runspec.Guards{Passed: true}}}}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []runspec.NodeID{"here", "elsewhere"} {
		if _, err := tenant.TransitionNode(ctx, ReadyNode{Ref: runspec.NodeRef{RunID: runspec.RunID(admitted.RunID), NodeID: id}, Actor: actor}); err != nil {
			t.Fatal(err)
		}
	}
	view, err := tenant.ReadRunView(ctx, admitted.RunID)
	if err != nil {
		t.Fatal(err)
	}
	return view
}

const waitingToBeClaimed = "ready, waiting to be claimed"

func jobDetails(view RunView) map[string]string {
	details := map[string]string{}
	for _, node := range view.Snapshot.Nodes {
		details[string(node.Ref.NodeID)] = node.StatusDetail
	}
	return details
}
