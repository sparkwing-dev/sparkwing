package nodehost

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/engine"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func TestPlanUnitAcceptsWithoutSchedulingOrFinishingRun(t *testing.T) {
	state, host, input := newOwnerFixture(t, false)
	host.Decide = func(store.ScheduleSnapshot) store.ScheduleDecision {
		t.Fatal("plan unit became the run owner")
		return store.ScheduleDecision{}
	}
	accepted, err := host.Plan(t.Context(), input)
	if err != nil || accepted.RunID != input.RunID || state.accepted.RunID != input.RunID || state.finished.Transition.RunID != "" {
		t.Fatalf("accepted=%+v finished=%+v error=%v", accepted, state.finished, err)
	}
	if !reflect.DeepEqual(state.trace, []string{"renew", "acquire", "prepare", "plan", "accept"}) {
		t.Fatalf("plan unit changed run lifecycle: %v", state.trace)
	}
}

type evalUnitStore struct {
	*ownerFixture
	submitted store.ExpansionSubmission
}

func (s *evalUnitStore) AcceptExpansion(_ context.Context, submission store.ExpansionSubmission) (store.AcceptedExpansion, error) {
	s.submitted = submission
	return store.AcceptedExpansion{Source: submission.Source, SourceGeneration: submission.SourceGeneration, State: runstate.ExpansionAccepted}, nil
}

func TestEvalUnitUsesIndependentLeaseAndSourceGeneration(t *testing.T) {
	state, host, input := newOwnerFixture(t, true)
	row := runstate.NodeRow{Ref: runspec.NodeRef{RunID: runspec.RunID(input.RunID), NodeID: "source"}, Generation: 0, Spec: json.RawMessage(`{"id":"source"}`), SpecHash: "source-hash", Status: runstate.StatusDone, Outcome: runstate.NodeMemoized, Expansion: runstate.ExpansionExpected}
	state.snapshot.Nodes = []runstate.NodeRow{row}
	s := &evalUnitStore{ownerFixture: state}
	host.Store = s
	input.Owner = runstate.Actor{Kind: runstate.ActorRunHost, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: "eval"}, CapabilityPrefix: "eval", NodeFence: runspec.NodeFence{RunID: "run", NodeID: "job", Holder: "source-holder", Generation: 0}}
	fence := capability.LeaseRef{Kind: capability.UnitEval, ID: "evaluation", Holder: "eval-holder", Generation: 7}
	var spec struct {
		Resolved struct {
			Engine engineid.Identity `json:"engine"`
		} `json:"resolved"`
	}
	if err := json.Unmarshal(input.Accepted.Spec, &spec); err != nil {
		t.Fatal(err)
	}
	host.Acquire = func(ctx context.Context, _ RunInput) (*source.Entry, error) {
		state.record("acquire")
		return &source.Entry{Engine: engine.Resolved{Identity: spec.Resolved.Engine}}, context.Cause(ctx)
	}
	host.Expand = func(_ context.Context, evaluation EvaluationInput, observed runstate.NodeRow, _ StorageBinding) (json.RawMessage, runspec.SecretRegistration, *store.ExpansionFailure, error) {
		if evaluation.Generation != 0 || runspec.NodeID(evaluation.NodeID) != row.Ref.NodeID || evaluation.SpecHash != row.SpecHash || observed.Generation != 0 {
			t.Fatal("eval replaced the source identity with its lease or a work attempt")
		}
		return json.RawMessage(`{"jobs":[]}`), runspec.SecretRegistration{Version: 1}, nil, nil
	}
	if err := host.Evaluate(t.Context(), input, string(row.Ref.NodeID), int64(row.Generation), fence); err != nil {
		t.Fatal(err)
	}
	if s.submitted.Actor != input.Owner || s.submitted.Source != row.Ref || s.submitted.SourceGeneration != 0 || string(s.submitted.Body) != `{"jobs":[]}` || state.finished.Transition.RunID != "" {
		t.Fatalf("submission=%+v finish=%+v", s.submitted, state.finished)
	}
}

func TestPlanUnitLosesLeaseBeforeAcquiring(t *testing.T) {
	state, host, input := newOwnerFixture(t, false)
	state.renewErr = &apierr.Error{Code: hosterr.Forbidden, Message: "lease lost"}
	_, err := host.Plan(t.Context(), input)
	if err == nil || !reflect.DeepEqual(state.trace, []string{"renew"}) {
		t.Fatalf("trace=%v error=%v", state.trace, err)
	}
}

func TestEvalUnitApprovalPredicateHasNoJobCapacityOrCompute(t *testing.T) {
	for _, skip := range []bool{false, true} {
		t.Run(map[bool]string{false: "open", true: "skip"}[skip], func(t *testing.T) {
			state, host, input := newOwnerFixture(t, true)
			job := nodewire.JobSpec{ID: "approval", Approval: &nodewire.ApprovalSpec{Message: "ship?"}, Closures: nodewire.ClosureSpec{SkipIf: []string{"guard"}}}
			spec, _ := json.Marshal(job)
			row := runstate.NodeRow{Ref: runspec.NodeRef{RunID: runspec.RunID(input.RunID), NodeID: "approval"}, Spec: spec, SpecHash: "approval-hash", Status: runstate.StatusPending}
			state.snapshot.Nodes = []runstate.NodeRow{row}
			input.Owner = runstate.Actor{Kind: runstate.ActorRunHost, CapabilityPrefix: "eval", Owner: runstate.OwnerLeaseRef{Kind: runstate.OwnerEval, EvalFence: runspec.EvalFence{RunID: runspec.RunID(input.RunID), SourceNodeID: "approval", SourceGeneration: 0, Holder: "evaluator", Generation: 7}}}
			fence := capability.LeaseRef{Kind: capability.UnitEval, ID: "evaluation", Holder: "evaluator", Generation: 7}
			host.executionAdmission = ComposeStartGate(&capacityProbe{admit: func(context.Context) (runstate.AcquireSlotResponse, error) {
				t.Fatal("approval acquired job capacity")
				return runstate.AcquireSlotResponse{}, nil
			}}, &LocalAdmission{Daemon: admissionAcquireFunc(func(context.Context, wingwire.AdmissionRequest, func(wingwire.Queued)) (Lease, error) {
				t.Fatal("approval acquired compute")
				return nil, nil
			})}, true)
			host.SkipPolicy = func(_ context.Context, in EvaluationInput, observed runstate.NodeRow, _ StorageBinding) (ownerLayerResult, error) {
				if in.NodeID != "approval" || in.Generation != 0 || observed.Ref != row.Ref {
					t.Fatal("approval changed source identity")
				}
				if !skip {
					return ownerLayerResult{}, nil
				}
				return ownerLayerResult{Transition: store.OwnerPolicyNode{Outcome: runstate.NodeSkipped, OwnerPolicy: &runstate.OwnerPolicyResult{Kind: runstate.PolicyApprovalBypass, Generation: 0}, Result: &runstate.NodeResult{Outcome: runstate.NodeSkipped, Reason: "skip_if"}}}, nil
			}
			if err := host.Evaluate(t.Context(), input, "approval", 0, fence); err != nil {
				t.Fatal(err)
			}
			state.mu.Lock()
			defer state.mu.Unlock()
			after := state.snapshot.Nodes[0]
			if skip && after.Outcome != runstate.NodeSkipped || !skip && after.Status != runstate.StatusApprovalPending {
				t.Fatalf("approval result=%+v", after)
			}
		})
	}
}

func TestEvalUnitReportsCommittedGeneratorFailure(t *testing.T) {
	state, host, input := newOwnerFixture(t, true)
	row := runstate.NodeRow{Ref: runspec.NodeRef{RunID: runspec.RunID(input.RunID), NodeID: "source"}, Spec: json.RawMessage(`{"id":"source"}`), SpecHash: "source-hash", Status: runstate.StatusDone, Outcome: runstate.NodeSuccess, Expansion: runstate.ExpansionExpected}
	state.snapshot.Nodes = []runstate.NodeRow{row}
	host.Store = &evalUnitStore{ownerFixture: state}
	input.Owner = runstate.Actor{Kind: runstate.ActorRunHost, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: "eval"}, CapabilityPrefix: "eval", NodeFence: runspec.NodeFence{RunID: "run", NodeID: "job", Holder: "source-holder", Generation: 0}}
	host.Acquire = func(context.Context, RunInput) (*source.Entry, error) { return nil, nil }
	host.Expand = func(context.Context, EvaluationInput, runstate.NodeRow, StorageBinding) (json.RawMessage, runspec.SecretRegistration, *store.ExpansionFailure, error) {
		t.Fatal("generator ran without source")
		return nil, runspec.SecretRegistration{}, nil, nil
	}
	var reported []WorkOutcome
	ctx := WithOutcomeNotify(t.Context(), func(o WorkOutcome) { reported = append(reported, o) })
	if err := host.Evaluate(ctx, input, "source", 0, capability.LeaseRef{Kind: capability.UnitEval, ID: "evaluation", Holder: "eval-holder", Generation: 7}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(reported, []WorkOutcome{{RunID: input.RunID, JobID: "source", State: string(runstate.NodeFailed)}}) {
		t.Fatalf("reported = %+v", reported)
	}
}

func sealCodeName(t *testing.T, state *ownerFixture, input *RunInput) {
	t.Helper()
	state.snapshot.Run.Spec.Resolved.Code = &runspec.CodeName{Name: "name", Measure: "a/b/c/e"}
	accepted, err := ownerAccepted(state.snapshot.Run)
	if err != nil {
		t.Fatal(err)
	}
	input.Accepted = &accepted
}

func TestEvalUnitRefusesAnotherProgramUnderANamedRun(t *testing.T) {
	state, host, input := newOwnerFixture(t, true)
	sealCodeName(t, state, &input)
	row := runstate.NodeRow{Ref: runspec.NodeRef{RunID: runspec.RunID(input.RunID), NodeID: "source"}, Spec: json.RawMessage(`{"id":"source"}`), SpecHash: "source-hash", Status: runstate.StatusDone, Outcome: runstate.NodeSuccess, Expansion: runstate.ExpansionExpected}
	state.snapshot.Nodes = []runstate.NodeRow{row}
	s := &evalUnitStore{ownerFixture: state}
	host.Store = s
	input.Owner = runstate.Actor{Kind: runstate.ActorRunHost, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: "eval"}, CapabilityPrefix: "eval", NodeFence: runspec.NodeFence{RunID: "run", NodeID: "job", Holder: "source-holder", Generation: 0}}
	host.Acquire = func(context.Context, RunInput) (*source.Entry, error) {
		return &source.Entry{Code: json.RawMessage(codeTestMeasure)}, nil
	}
	host.Expand = func(context.Context, EvaluationInput, runstate.NodeRow, StorageBinding) (json.RawMessage, runspec.SecretRegistration, *store.ExpansionFailure, error) {
		t.Error("the generator ran another program")
		return json.RawMessage(`{"jobs":[]}`), runspec.SecretRegistration{Version: 1}, nil, nil
	}
	if err := host.Evaluate(t.Context(), input, "source", 0, capability.LeaseRef{Kind: capability.UnitEval, ID: "evaluation", Holder: "eval-holder", Generation: 7}); err != nil {
		t.Fatal(err)
	}
	if failure := s.submitted.Failure; failure == nil || failure.Code != hosterr.SpecDrift || !strings.Contains(failure.MaskedError, "built code changed") {
		t.Fatalf("submission = %+v", s.submitted)
	}
}

func TestEvalUnitApprovalRefusesAnotherProgramUnderANamedRun(t *testing.T) {
	state, host, input := newOwnerFixture(t, true)
	sealCodeName(t, state, &input)
	job := nodewire.JobSpec{ID: "approval", Approval: &nodewire.ApprovalSpec{Message: "ship?"}, Closures: nodewire.ClosureSpec{SkipIf: []string{"guard"}}}
	spec, err := json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	state.snapshot.Nodes = []runstate.NodeRow{{Ref: runspec.NodeRef{RunID: runspec.RunID(input.RunID), NodeID: "approval"}, Spec: spec, SpecHash: "approval-hash", Status: runstate.StatusPending}}
	input.Owner = runstate.Actor{Kind: runstate.ActorRunHost, CapabilityPrefix: "eval", Owner: runstate.OwnerLeaseRef{Kind: runstate.OwnerEval, EvalFence: runspec.EvalFence{RunID: runspec.RunID(input.RunID), SourceNodeID: "approval", Holder: "evaluator", Generation: 7}}}
	host.Acquire = func(context.Context, RunInput) (*source.Entry, error) {
		return &source.Entry{Code: json.RawMessage(codeTestMeasure)}, nil
	}
	host.SkipPolicy = func(context.Context, EvaluationInput, runstate.NodeRow, StorageBinding) (ownerLayerResult, error) {
		t.Error("the predicate ran another program")
		return ownerLayerResult{}, nil
	}
	if err := host.Evaluate(t.Context(), input, "approval", 0, capability.LeaseRef{Kind: capability.UnitEval, ID: "evaluation", Holder: "evaluator", Generation: 7}); err != nil {
		t.Fatal(err)
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if after := state.snapshot.Nodes[0]; after.Outcome != runstate.NodeFailed {
		t.Fatalf("approval = %+v", after)
	}
}
