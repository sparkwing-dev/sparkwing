package nodehost

import (
	"context"
	"sync/atomic"
	"testing"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

type settlingFixture struct {
	*ownerFixture
	refusal error
	refused *atomic.Bool
}

// hack: another writer, such as the run's cancellation, settles the job just before the owner's
// own terminal transition for it arrives.
func (s settlingFixture) TransitionNode(ctx context.Context, command store.NodeCommand) (runstate.Applied, error) {
	if dependency, ok := command.(store.DependencyNode); ok && s.refused.CompareAndSwap(false, true) {
		if _, err := s.ownerFixture.TransitionNode(ctx, store.ReportNode{Ref: dependency.Ref, Outcome: runstate.NodeCancelled}); err != nil {
			return runstate.Applied{}, err
		}
		return runstate.Applied{}, s.refusal
	}
	return s.ownerFixture.TransitionNode(ctx, command)
}

// safety: a terminal transition refused because another writer already settled the job reads the
// run again and reschedules instead of failing the run.
func TestOwnerReschedulesWhenAnotherWriterSettledTheJob(t *testing.T) {
	for name, refusal := range map[string]error{
		"in process":           &store.ErrIllegalTransition{From: "pending", To: "done", Reason: store.ReasonTerminal},
		"through a controller": &apierr.Error{Code: hosterr.IllegalTransition, Message: "state transition refused", Details: map[string]any{"reason": string(store.ReasonTerminal)}},
	} {
		t.Run(name, func(t *testing.T) {
			state, host, input := newOwnerFixture(t, true)
			state.snapshot.Nodes = append(state.snapshot.Nodes, runstate.NodeRow{Ref: runspec.NodeRef{RunID: "run", NodeID: "dependent"}, Spec: marshalEventFixture(t, nodewire.JobSpec{ID: "dependent"}), Status: runstate.StatusPending, SpecHash: "job"})
			host.Store = settlingFixture{ownerFixture: state, refusal: refusal, refused: &atomic.Bool{}}
			host.Decide = func(graph store.ScheduleSnapshot) store.ScheduleDecision {
				if graph.Nodes[0].Status != string(runstate.StatusDone) {
					return store.ScheduleDecision{Nodes: []store.NodeDecision{{NodeID: "dependent", Kind: store.DecisionTerminal, Outcome: string(runstate.NodeSkipped)}}}
				}
				return store.ScheduleDecision{Outcome: "success"}
			}
			if _, err := host.Run(t.Context(), input); err != nil {
				t.Fatalf("the owner failed the run on a job another writer settled: %v", err)
			}
		})
	}
}

type cancellingFixture struct {
	*ownerFixture
	refusal error
	settled *atomic.Bool
	refused *atomic.Int64
}

// hack: the run's cancellation settles every unfinished job just before the owner's first write
// arrives, and every later write for those jobs is refused as terminal.
func (s cancellingFixture) TransitionNode(ctx context.Context, command store.NodeCommand) (runstate.Applied, error) {
	ref, _ := store.NodeCommandAuthority(command)
	if s.settled.CompareAndSwap(false, true) {
		snapshot, err := s.ReadSnapshot(ctx, "run")
		if err != nil {
			return runstate.Applied{}, err
		}
		for _, row := range snapshot.Nodes {
			if row.Status != runstate.StatusDone {
				if _, err := s.ownerFixture.TransitionNode(ctx, store.ReportNode{Ref: row.Ref, Outcome: runstate.NodeCancelled}); err != nil {
					return runstate.Applied{}, err
				}
			}
		}
	}
	if row, err := s.ReadNode(ctx, ref); err == nil && row.Status == runstate.StatusDone {
		s.refused.Add(1)
		return runstate.Applied{}, s.refusal
	}
	return s.ownerFixture.TransitionNode(ctx, command)
}

// safety: once one write of a pass learns another writer settled its job, the rest of that pass's
// batch is stale; neither a later synchronous skip nor an asynchronous release may fail the run.
func TestOwnerSurvivesACancellationThatSettlesAWholeBatch(t *testing.T) {
	for name, decisions := range map[string][]store.NodeDecision{
		"a skip, then a release": {{NodeID: "dependent", Kind: store.DecisionTerminal, Outcome: string(runstate.NodeSkipped)}, {NodeID: "independent", Kind: store.DecisionReady}},
		"a release alone":        {{NodeID: "independent", Kind: store.DecisionReady}},
	} {
		for form, refusal := range map[string]error{
			"in process":           &store.ErrIllegalTransition{From: "pending", To: "ready", Reason: store.ReasonTerminal},
			"through a controller": &apierr.Error{Code: hosterr.IllegalTransition, Message: "state transition refused", Details: map[string]any{"reason": string(store.ReasonTerminal)}},
		} {
			t.Run(name+"/"+form, func(t *testing.T) {
				state, host, input := newOwnerFixture(t, true)
				for _, id := range []string{"dependent", "independent"} {
					state.snapshot.Nodes = append(state.snapshot.Nodes, runstate.NodeRow{Ref: runspec.NodeRef{RunID: "run", NodeID: runspec.NodeID(id)}, Spec: marshalEventFixture(t, nodewire.JobSpec{ID: id}), Status: runstate.StatusPending, SpecHash: "job"})
				}
				refused := &atomic.Int64{}
				host.Store = cancellingFixture{ownerFixture: state, refusal: refusal, settled: &atomic.Bool{}, refused: refused}
				setTestPolicies(&host, func(context.Context, testPolicyName, EvaluationInput, runstate.NodeRow, StorageBinding) (ownerLayerResult, error) {
					return ownerLayerResult{}, nil
				})
				host.Decide = func(graph store.ScheduleSnapshot) store.ScheduleDecision {
					for _, node := range graph.Nodes {
						if node.Status != string(runstate.StatusDone) {
							return store.ScheduleDecision{Nodes: decisions}
						}
					}
					return store.ScheduleDecision{Outcome: "cancelled"}
				}
				if _, err := host.Run(t.Context(), input); err != nil {
					t.Fatalf("the owner failed the run on jobs its cancellation settled: %v", err)
				}
				// safety: the first refusal ends the pass, so no later write of its stale batch is tried.
				if got := refused.Load(); got != 1 {
					t.Fatalf("%d writes were refused, want only the first", got)
				}
			})
		}
	}
}

// safety: an approval's release writes its skip policy result before it opens the approval; when
// the run's cancellation settled the job first, that refused write ends the release, not the run.
func TestOwnerSurvivesACancellationBeforeAnApprovalPolicyWrites(t *testing.T) {
	for form, refusal := range map[string]error{
		"in process":           &store.ErrIllegalTransition{From: "pending", To: "done", Reason: store.ReasonTerminal},
		"through a controller": &apierr.Error{Code: hosterr.IllegalTransition, Message: "state transition refused", Details: map[string]any{"reason": string(store.ReasonTerminal)}},
	} {
		t.Run(form, func(t *testing.T) {
			state, host, input := newOwnerFixture(t, true)
			state.snapshot.Nodes = append(state.snapshot.Nodes, runstate.NodeRow{Ref: runspec.NodeRef{RunID: "run", NodeID: "gated"}, Spec: marshalEventFixture(t, nodewire.JobSpec{ID: "gated"}), Status: runstate.StatusPending, SpecHash: "job"})
			refused := &atomic.Int64{}
			host.Store = cancellingFixture{ownerFixture: state, refusal: refusal, settled: &atomic.Bool{}, refused: refused}
			setTestPolicies(&host, func(_ context.Context, name testPolicyName, _ EvaluationInput, row runstate.NodeRow, _ StorageBinding) (ownerLayerResult, error) {
				if name.Name != "skip_if" {
					return ownerLayerResult{}, nil
				}
				return ownerLayerResult{Transition: store.OwnerPolicyNode{OwnerPolicy: &runstate.OwnerPolicyResult{Kind: runstate.PolicyApprovalBypass, Generation: row.Generation}, Result: &runstate.NodeResult{Outcome: runstate.NodeSkipped, Reason: "skip_if"}, Outcome: runstate.NodeSkipped}}, nil
			})
			host.Decide = func(graph store.ScheduleSnapshot) store.ScheduleDecision {
				if graph.Nodes[0].Status != string(runstate.StatusDone) {
					return store.ScheduleDecision{Nodes: []store.NodeDecision{{NodeID: "gated", Kind: store.DecisionApproval}}}
				}
				return store.ScheduleDecision{Outcome: "cancelled"}
			}
			if _, err := host.Run(t.Context(), input); err != nil {
				t.Fatalf("the owner failed the run on an approval its cancellation settled: %v", err)
			}
			if got := refused.Load(); got != 1 {
				t.Fatalf("%d writes were refused, want only the policy write", got)
			}
		})
	}
}
