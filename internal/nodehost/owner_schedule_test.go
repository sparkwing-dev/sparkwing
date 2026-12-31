package nodehost

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/engine"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/lease"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func TestOwnerHostApprovalStopsBeforeComputeLayers(t *testing.T) {
	f, host, input := newOwnerFixture(t, true)
	f.snapshot.Run.State = runstate.RunRunning
	f.snapshot.Nodes = []runstate.NodeRow{{Ref: runspec.NodeRef{RunID: "run", NodeID: "gate"}, Spec: json.RawMessage(`{"id":"gate"}`), Status: runstate.StatusPending}}
	var layers []string
	setTestPolicies(&host, func(_ context.Context, layer testPolicyName, _ EvaluationInput, _ runstate.NodeRow, binding StorageBinding) (ownerLayerResult, error) {
		layers = append(layers, layer.Name)
		if layer.Name == "admission" {
			return ownerLayerResult{}, errors.New("approval entered compute policy")
		}
		return ownerLayerResult{}, nil
	})
	host.Decide = func(s store.ScheduleSnapshot) store.ScheduleDecision {
		if s.Nodes[0].Status == string(runstate.StatusPending) {
			return store.ScheduleDecision{Nodes: []store.NodeDecision{{NodeID: "gate", Kind: store.DecisionApproval}}}
		}
		return store.ScheduleDecision{}
	}
	waiting := errors.New("waiting for human decision")
	wait := host.Wait
	host.Wait = func(ctx context.Context, s store.RunSnapshot) error {
		if s.Nodes[0].Status == runstate.StatusApprovalPending {
			return waiting
		}
		return wait(ctx, s)
	}
	_, err := host.Run(t.Context(), input)
	if !errors.Is(err, waiting) {
		t.Fatalf("approval did not reach human wait: %v", err)
	}
	if !reflect.DeepEqual(layers, []string{"debug", "skip_if"}) {
		t.Fatalf("approval layers = %v", layers)
	}
}

func TestOwnerHostAcquisitionUsesPersistedAcceptance(t *testing.T) {
	f, h, in := newOwnerFixture(t, true)
	in.Accepted = nil
	h.Acquire = func(_ context.Context, got RunInput) (*source.Entry, error) {
		if got.Accepted == nil || got.Accepted.SpecHash != string(f.snapshot.Run.Spec.Hash) {
			t.Error("source did not receive the accepted seal")
		}
		return &source.Entry{}, nil
	}
	if _, err := h.Run(t.Context(), in); err != nil {
		t.Fatal(err)
	}
}

func TestOwnerHostRefusesChangedResumeBeforeAcquisition(t *testing.T) {
	_, h, in := newOwnerFixture(t, true)
	in.Accepted.PlanHash = "changed"
	h.Acquire = func(context.Context, RunInput) (*source.Entry, error) {
		t.Error("acquired changed resume")
		return &source.Entry{}, nil
	}
	if _, err := h.Run(t.Context(), in); err == nil {
		t.Fatal("accepted changed resume")
	}
}

func TestOwnerHostBlockedLayerDoesNotBlockSibling(t *testing.T) {
	f, h, in := newOwnerFixture(t, true)
	for _, id := range []string{"blocked", "sibling"} {
		f.snapshot.Nodes = append(f.snapshot.Nodes, runstate.NodeRow{Ref: runspec.NodeRef{RunID: "run", NodeID: runspec.NodeID(id)}, Spec: marshalEventFixture(t, nodewire.JobSpec{ID: id}), Status: runstate.StatusPending})
	}
	blocked := make(chan struct{})
	released := make(chan struct{})
	h.Decide = func(s store.ScheduleSnapshot) store.ScheduleDecision {
		d := store.ScheduleDecision{}
		for _, row := range s.Nodes {
			if row.Outcome == "" {
				d.Nodes = append(d.Nodes, store.NodeDecision{NodeID: row.ID, Kind: store.DecisionReady})
			}
		}
		if len(d.Nodes) == 0 {
			d.Outcome = "success"
		}
		return d
	}
	setTestPolicies(&h, func(ctx context.Context, layer testPolicyName, _ EvaluationInput, row runstate.NodeRow, binding StorageBinding) (ownerLayerResult, error) {
		if layer.Name != "debug" {
			t.Fatalf("unexpected layer after terminal transition: %s", layer.Name)
		}
		if row.Ref.NodeID == "blocked" {
			close(blocked)
			select {
			case <-released:
			case <-ctx.Done():
				return ownerLayerResult{}, context.Cause(ctx)
			}
		} else {
			<-blocked
			close(released)
		}
		return ownerLayerResult{Transition: store.DependencyNode{Outcome: runstate.NodeSkipped}}, nil
	})
	if _, err := h.Run(t.Context(), in); err != nil {
		t.Fatal(err)
	}
}

func TestOwnerHostCommittedFailureRemainsSchedulable(t *testing.T) {
	f, h, _ := newOwnerFixture(t, true)
	sentinel := errors.New("attempt timed out")
	for _, status := range []runstate.NodeStatus{runstate.StatusPending, runstate.StatusDone} {
		f.snapshot.Nodes = []runstate.NodeRow{{Ref: runspec.NodeRef{RunID: "run", NodeID: "job"}, Spec: json.RawMessage(`{"id":"job"}`), Status: status}}
		if status == runstate.StatusDone {
			f.snapshot.Nodes[0].Outcome = runstate.NodeFailed
		}
		err := h.executionError(t.Context(), "run", ownerExecution{nodeID: "job", err: sentinel}, runstate.Actor{})
		if status == runstate.StatusDone && err != nil {
			t.Fatal("committed job failure aborted its owner", err)
		}
		if status == runstate.StatusPending && !errors.Is(err, sentinel) {
			t.Fatal("uncommitted failure was swallowed", err)
		}
	}
}

func TestOwnerLogsAFailureItsSettledJobCannotCarry(t *testing.T) {
	refused := &apierr.Error{Code: hosterr.LockHeld, Message: "claim moved on"}
	for _, tc := range []struct {
		name   string
		err    error
		logged bool
	}{
		{"unreleased admission", errors.Join(errors.New("admission lease not released: hunter2"), context.Canceled), true},
		{"lost authority", refused, false},
	} {
		for _, stage := range []string{"execution", "reconciliation"} {
			t.Run(tc.name+" during "+stage, func(t *testing.T) {
				hostLog := captureHostLog(t)
				f, h, in := newOwnerFixture(t, true)
				h.Masker = testMasker("hunter2")
				ref := runspec.NodeRef{RunID: "run", NodeID: "job"}
				f.snapshot.Nodes = []runstate.NodeRow{{Ref: ref, Status: runstate.StatusDone, Outcome: runstate.NodeSuccess}}
				var err error
				if stage == "execution" {
					err = h.executionError(t.Context(), "run", ownerExecution{nodeID: "job", err: tc.err}, runstate.Actor{})
				} else {
					h.Store = &ownerReconcileProbe{OwnerStore: f, err: tc.err}
					h.Executor = ownerNodeFunc(func(context.Context, NodeInput) error { return nil })
					err = h.execute(t.Context(), t.Context(), in, *in.Accepted, &source.Entry{}, store.ReconcileRequest{Ref: ref}, localTurn{})
				}
				if err != nil {
					t.Fatalf("settled job stopped its owner: %v", err)
				}
				got := hostLog.String()
				if strings.Contains(got, "admission lease not released") != tc.logged || strings.Contains(got, "claim moved on") || strings.Contains(got, "hunter2") {
					t.Errorf("host log = %q, want the masked failure logged = %t", got, tc.logged)
				}
			})
		}
	}
}

func TestOwnerHostRemoteDispatchNeverSelfClaims(t *testing.T) {
	f, h, in := newOwnerFixture(t, true)
	row := runstate.NodeRow{Ref: runspec.NodeRef{RunID: "run", NodeID: "job"}, Spec: json.RawMessage(`{"id":"job"}`), Status: runstate.StatusPending}
	f.snapshot.Nodes = []runstate.NodeRow{row}
	setTestPolicies(&h, func(context.Context, testPolicyName, EvaluationInput, runstate.NodeRow, StorageBinding) (ownerLayerResult, error) {
		return ownerLayerResult{}, nil
	})
	request, err := releasedRequest(&h, t.Context(), in, *in.Accepted, &source.Entry{}, row, store.DecisionReady)
	if err != nil || request != nil {
		t.Fatalf("request=%+v error=%v", request, err)
	}
	if len(f.trace) != 1 || f.trace[0] != "ready" {
		t.Fatalf("trace=%v", f.trace)
	}
}

func FuzzOwnerHostSelfClaimPreservesExecutionIdentity(f *testing.F) {
	f.Add("granted", "team=one", uint8(0))
	f.Add("granted", "team=two", uint8(1))
	f.Add("granted", "team=three", uint8(2))
	f.Add("granted", "team=four", uint8(4))
	f.Fuzz(func(t *testing.T, name, label string, flags uint8) {
		input, state, _, _ := executorFixture(t)
		runner := nodewire.RunnerIdentity{Name: name, Type: "agent", Labels: []string{label}}
		expires := time.Now().Add(time.Hour)
		state.row.LeaseExpiresAt = &expires
		claim := &runstate.ClaimAward{Holder: state.row.ClaimedBy, CapabilityPrefix: state.row.CapabilityPrefix, Generation: state.row.Generation, LeaseExpiresAt: expires}
		if flags&1 != 0 {
			claim.Generation++
		}
		probe := &ownerReconcileProbe{OwnerStore: &ownerFixture{}, result: runstate.ReconciledNode{Kind: runstate.Execute, Node: state.row, Claim: claim, Bearer: []byte("private-award")}}
		adopted, executed := false, false
		h := OwnerHost{executionAdmission: ComposeStartGate(probe.OwnerStore.(*ownerFixture), nil, false), Masker: testMasker(), Store: probe, Lease: lease.Keeper{Interval: time.Minute, Lease: time.Hour}, AdoptClaim: func(_ context.Context, award runstate.ReconciledNode) error {
			adopted = true
			if string(award.Bearer) != "private-award" {
				t.Fatal("private award lost before adoption")
			}
			if flags&4 != 0 {
				return errors.New("award adoption refused")
			}
			award.Claim.Generation++
			return nil
		}, Executor: ownerNodeFunc(func(_ context.Context, got NodeInput) error {
			executed = true
			if !reflect.DeepEqual(got.GrantedRunner, runner) || !reflect.DeepEqual(got.Engine, input.Engine) || got.Generation != state.row.Generation || got.SpecHash != state.row.SpecHash || got.Authority != input.Authority || got.Entry != input.Entry {
				t.Fatal("owner replaced persisted execution identity")
			}
			return nil
		})}
		if flags&2 != 0 {
			h.AdoptClaim = nil
		}
		err := h.execute(t.Context(), t.Context(), RunInput{GrantedRunner: runner}, input.Accepted, input.Entry, store.ReconcileRequest{Ref: state.row.Ref}, localTurn{})
		valid := flags&1 == 0 && name != "" && flags&2 == 0
		if (err == nil) != (valid && flags&4 == 0) || adopted != valid || executed != (valid && flags&4 == 0) {
			t.Fatalf("flags=%d valid=%v adopted=%v executed=%v error=%v", flags, valid, adopted, executed, err)
		}
	})
}

func TestOwnerHostWaitRetainsFollowerCleanupFailure(t *testing.T) {
	for _, completed := range []bool{false, true} {
		t.Run(map[bool]string{false: "cancelled", true: "job completed"}[completed], func(t *testing.T) {
			_, h, _ := newOwnerFixture(t, true)
			cleanup := errors.New("subscription did not join")
			h.Wait = func(ctx context.Context, _ store.RunSnapshot) error {
				<-ctx.Done()
				return errors.Join(ctx.Err(), cleanup)
			}
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			result := make(chan ownerExecution, 1)
			cause := errors.New("owner revoked")
			if completed {
				result <- ownerExecution{nodeID: "build"}
			} else {
				cancel(cause)
			}
			_, err := h.wait(ctx, store.RunSnapshot{}, result)
			if !errors.Is(err, cleanup) || !completed && !errors.Is(err, cause) {
				t.Fatalf("wait discarded cleanup or cancellation cause: %v", err)
			}
		})
	}
}

func TestOwnerHostWaitIgnoresOnlyItsRequestedCancellation(t *testing.T) {
	_, h, _ := newOwnerFixture(t, true)
	h.Wait = func(ctx context.Context, _ store.RunSnapshot) error {
		<-ctx.Done()
		return errors.Join(ctx.Err())
	}
	done := make(chan ownerExecution, 1)
	done <- ownerExecution{nodeID: "build"}
	result, err := h.wait(t.Context(), store.RunSnapshot{}, done)
	if err != nil || result == nil || result.nodeID != "build" {
		t.Fatalf("wait = %+v, %v", result, err)
	}
}

type ownerReconcileProbe struct {
	OwnerStore
	request store.ReconcileRequest
	result  runstate.ReconciledNode
	err     error
}

func (s *ownerReconcileProbe) ReconcileNode(_ context.Context, request store.ReconcileRequest) (runstate.ReconciledNode, error) {
	s.request = request
	return s.result, s.err
}

func TestOwnerHostRequestsHolderCancellationThroughTransition(t *testing.T) {
	f, h, input := newOwnerFixture(t, true)
	row := runstate.NodeRow{Ref: runspec.NodeRef{RunID: "run", NodeID: "job"}, Generation: 4, Status: runstate.StatusRunning, ClaimedBy: "remote"}
	if err := h.apply(t.Context(), input, *input.Accepted, &source.Entry{}, row, store.NodeDecision{Kind: store.DecisionCancelHolder, NodeID: "job", Generation: 4}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.trace, []string{"cancelled"}) {
		t.Fatal(f.trace)
	}
}

func TestOwnerHostPassesOwnerStorageToLayerPolicies(t *testing.T) {
	_, host, input := newOwnerFixture(t, true)
	input.Storage = StorageBinding{Bytes: executorStorageBytes{}, Records: executorStorageRecords{}}
	input.GrantedRunner = nodewire.RunnerIdentity{Name: "granted", Type: "agent", Labels: []string{"native"}}
	entry := &source.Entry{Engine: engine.Resolved{Identity: engineid.Identity{Version: "selected"}}}
	row := runstate.NodeRow{Ref: runspec.NodeRef{RunID: "run", NodeID: "job"}, Spec: json.RawMessage(`{"id":"job"}`), Status: runstate.StatusPending, Generation: 7, SpecHash: "job-seal"}
	policies := 0
	setTestPolicies(&host, func(_ context.Context, _ testPolicyName, evaluation EvaluationInput, persisted runstate.NodeRow, binding StorageBinding) (ownerLayerResult, error) {
		if !reflect.DeepEqual(binding, input.Storage) {
			t.Fatal("owner policy lost its bound storage clients")
		}
		if evaluation.Entry != entry || !reflect.DeepEqual(evaluation.Engine, entry.Engine) || !reflect.DeepEqual(evaluation.GrantedRunner, input.GrantedRunner) || !reflect.DeepEqual(evaluation.Accepted, *input.Accepted) || persisted.Ref != row.Ref || runspec.NodeID(evaluation.NodeID) != row.Ref.NodeID || runspec.ClaimGeneration(evaluation.Generation) != row.Generation || evaluation.SpecHash != row.SpecHash || evaluation.RouteBinding.RunID != input.RunID || runspec.NodeID(evaluation.RouteBinding.JobID) != row.Ref.NodeID {
			t.Fatal("owner policy lost acquired code or persisted evaluation identity")
		}
		policies++
		return ownerLayerResult{}, nil
	})
	if _, err := releasedRequest(&host, t.Context(), input, *input.Accepted, entry, row, store.DecisionReady); err != nil {
		t.Fatal(err)
	}
	if policies != 2 {
		t.Fatalf("owner policies=%d", policies)
	}
}

func releasedRequest(h *OwnerHost, ctx context.Context, input RunInput, accepted AcceptedRun, entry *source.Entry, row runstate.NodeRow, kind store.DecisionKind) (*store.ReconcileRequest, error) {
	var result *store.ReconcileRequest
	snapshot, err := h.Store.ReadSnapshot(ctx, input.RunID)
	if err != nil {
		return nil, err
	}
	err = h.release(ctx, input, accepted, entry, snapshot.Run, row, kind, nil, nil, func(_ context.Context, request store.ReconcileRequest) error {
		result = &request
		return nil
	})
	return result, err
}
