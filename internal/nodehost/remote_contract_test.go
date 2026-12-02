package nodehost

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

type ownerOperationWire struct {
	controllerwire.Controller
	reconcile  controllerwire.ReconcileResponse
	expansion  controllerwire.ExpansionAccepted
	request    controllerwire.ReconcileRequest
	submission controllerwire.ExpansionSubmission
	run, job   string
	err        error
}

func (f *ownerOperationWire) ReconcileJob(_ context.Context, run, job string, request controllerwire.ReconcileRequest) (controllerwire.ReconcileResponse, error) {
	f.run, f.job, f.request = run, job, request
	return f.reconcile, f.err
}

func (f *ownerOperationWire) AcceptExpansion(_ context.Context, run, job string, request controllerwire.ExpansionSubmission) (controllerwire.ExpansionAccepted, error) {
	f.run, f.job, f.submission = run, job, request
	return f.expansion, f.err
}

func executionWireFixture() controllerwire.ExecutionJob {
	now := time.Unix(1234, 0)
	declaration := nodewire.JobSpec{ID: "job", Steps: []nodewire.StepSpec{{ID: "body"}}}
	spec, _ := json.Marshal(declaration)
	return controllerwire.ExecutionJob{
		JobDetail: controllerwire.JobDetail{ID: "job", Status: "pending", Generation: 4, Attempt: 0, StateSeq: 11, Expansion: "expected", StartedAt: &now},
		Spec:      spec, SpecHash: "job-hash", Execution: runspec.JobExecutionSettings{Retry: runspec.Setting[int]{Optional: runspec.Optional[int]{Set: true, Value: 3}}},
		ApplicationRetries: 2, Disruptions: 1, ReadyAt: &now, LeaseExpiresAt: &now, ClaimedBy: "holder", CapabilityPrefix: "claim-prefix", OwnerCapabilityPrefix: "owner-prefix", ExpansionDigest: "accepted-body",
	}
}

func TestRemoteReconciliationRetainsPrivateAwardAndExecutionState(t *testing.T) {
	job := executionWireFixture()
	f := &ownerOperationWire{reconcile: controllerwire.ReconcileResponse{
		Kind: string(runstate.Execute), Job: job,
		Claim: &controllerwire.ClaimedUnit{
			Unit: capability.UnitNode, RunID: "run", JobID: "job", Capability: "private-award", LeaseExpiresAt: *job.LeaseExpiresAt,
			Binding: capability.Binding{Kind: capability.BindingNode, RunID: "run", NodeID: "job", Holder: "holder", Generation: 4},
		},
	}}
	source := &runstate.MaterializeSource{Kind: runstate.SourceManualRetry, Source: runspec.AttemptIdentity{RunID: "previous", NodeID: "source", Attempt: 7, Generation: 2}}
	request := store.ReconcileRequest{Ref: runspec.NodeRef{RunID: "run", NodeID: "job"}, Policy: runstate.SourceManualRetry, Source: source}
	got, err := (&RemoteOwnerStore{Controller: f}).ReconcileNode(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Bearer) != "private-award" || got.Node.OwnerCapabilityPrefix != "owner-prefix" || got.Node.ApplicationRetries != 2 || got.Node.Disruptions != 1 || got.Node.StateSeq != 11 || got.Node.ExpansionDigest != "accepted-body" || got.Node.Attempt != 0 || !reflect.DeepEqual(got.Node.Execution, job.Execution) || !bytes.Equal(got.Node.Spec, job.Spec) {
		t.Fatalf("lost execution state: %+v", got)
	}
	if f.run != "run" || f.job != "job" || f.request.Source.Attempt != source.Source || f.request.Policy != "manual_retry" {
		t.Fatal("changed reconciliation request")
	}
	originalResponse := f.reconcile
	for _, mutation := range []string{"missing bearer", "wrong generation", "wrong ordinal", "wrong job", "wrong lease", "probe awards"} {
		t.Run(mutation, func(t *testing.T) {
			changed := originalResponse
			claim := *changed.Claim
			changed.Claim = &claim
			probe := request
			switch mutation {
			case "missing bearer":
				claim.Capability = ""
			case "wrong generation":
				claim.Binding.Generation++
			case "wrong ordinal":
				claim.Binding.Attempt++
			case "wrong job":
				claim.Binding.NodeID = "other"
			case "wrong lease":
				claim.LeaseExpiresAt = claim.LeaseExpiresAt.Add(time.Second)
			case "probe awards":
				probe.MaterializeOnly = true
			}
			f.reconcile = changed
			if _, err := (&RemoteOwnerStore{Controller: f}).ReconcileNode(t.Context(), probe); err == nil {
				t.Fatal("accepted inconsistent execution award")
			}
		})
	}
}

func TestRemoteReconciliationAcceptsReawardAfterLapsedAttempt(t *testing.T) {
	job := executionWireFixture()
	job.Attempt, job.StartedAt = 1, nil
	claim := controllerwire.ClaimedUnit{
		Unit: capability.UnitNode, RunID: "run", JobID: "job", Capability: "private-award", LeaseExpiresAt: *job.LeaseExpiresAt,
		Binding: capability.Binding{Kind: capability.BindingNode, RunID: "run", NodeID: "job", Holder: "holder", Generation: 4},
	}
	f := &ownerOperationWire{reconcile: controllerwire.ReconcileResponse{Kind: string(runstate.Execute), Job: job, Claim: &claim}}
	request := store.ReconcileRequest{Ref: runspec.NodeRef{RunID: "run", NodeID: "job"}, Policy: runstate.SourceNone}
	got, err := (&RemoteOwnerStore{Controller: f}).ReconcileNode(t.Context(), request)
	if err != nil {
		t.Fatal("requeued job refused its next award:", err)
	}
	if got.Node.Attempt != 1 || got.Claim == nil {
		t.Fatalf("next start lost the lapsed ordinal: %+v", got)
	}
	named := claim
	named.Binding.Attempt = 1
	f.reconcile.Claim = &named
	if _, err := (&RemoteOwnerStore{Controller: f}).ReconcileNode(t.Context(), request); err == nil {
		t.Fatal("unstarted award named the lapsed attempt")
	}
}

func FuzzRemoteReconciliationKeepsOwnerAndNodeAwardsSeparate(f *testing.F) {
	f.Add("owner", "node", "holder")
	f.Add("", "\x00/\"", "other")
	f.Fuzz(func(t *testing.T, owner, node, holder string) {
		job := executionWireFixture()
		job.OwnerCapabilityPrefix, job.CapabilityPrefix, job.ClaimedBy = "owner:"+owner, "node:"+node, "holder:"+holder
		response := controllerwire.ReconcileResponse{Kind: string(runstate.Execute), Job: job, Claim: &controllerwire.ClaimedUnit{
			Unit: capability.UnitNode, RunID: "run", JobID: "job", Capability: "private-award", LeaseExpiresAt: *job.LeaseExpiresAt,
			Binding: capability.Binding{Kind: capability.BindingNode, RunID: "run", NodeID: "job", Holder: job.ClaimedBy, Generation: job.Generation},
		}}
		body, err := json.Marshal(response)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(body, &response); err != nil {
			t.Fatal(err)
		}
		got, err := (&RemoteOwnerStore{Controller: &ownerOperationWire{reconcile: response}}).ReconcileNode(t.Context(), store.ReconcileRequest{Ref: runspec.NodeRef{RunID: "run", NodeID: "job"}, Policy: runstate.SourceNone})
		if err != nil || got.Node.OwnerCapabilityPrefix != response.Job.OwnerCapabilityPrefix || got.Node.CapabilityPrefix != response.Job.CapabilityPrefix || got.Claim == nil || got.Claim.CapabilityPrefix == got.Node.OwnerCapabilityPrefix || got.Claim.Holder != response.Job.ClaimedBy {
			t.Fatalf("wire erased or substituted independently awarded authority: %+v: %v", got, err)
		}
	})
}

func TestRemoteReconciliationPreservesNonexecutingResults(t *testing.T) {
	for _, kind := range []runstate.ReconcileKind{runstate.KeepTerminal, runstate.Materialize, runstate.WaitHolder, runstate.Dispatch} {
		t.Run(string(kind), func(t *testing.T) {
			job := executionWireFixture()
			if kind == runstate.KeepTerminal || kind == runstate.Materialize {
				job.Status, job.Outcome = "done", "memoized"
			}
			if kind == runstate.Dispatch {
				job.ClaimedBy = ""
				job.CapabilityPrefix = ""
				job.LeaseExpiresAt = nil
			}
			f := &ownerOperationWire{reconcile: controllerwire.ReconcileResponse{Kind: string(kind), Job: job}}
			got, err := (&RemoteOwnerStore{Controller: f}).ReconcileNode(t.Context(), store.ReconcileRequest{Ref: runspec.NodeRef{RunID: "run", NodeID: "job"}, MaterializeOnly: true})
			if err != nil || got.Kind != kind || got.Claim != nil || len(got.Bearer) != 0 || !f.request.MaterializeOnly {
				t.Fatalf("result=%+v err=%v", got, err)
			}
		})
	}
}

func TestRemoteReconciliationDispatchesAfterPlacementChanges(t *testing.T) {
	job := executionWireFixture()
	job.ClaimedBy, job.CapabilityPrefix = "", ""
	job.LeaseExpiresAt = nil
	now := time.Now()
	job.ReadyAt = &now
	wire := &ownerOperationWire{reconcile: controllerwire.ReconcileResponse{Kind: string(runstate.Dispatch), Job: job}}
	result, err := (&RemoteOwnerStore{Controller: wire}).ReconcileNode(t.Context(), store.ReconcileRequest{Ref: runspec.NodeRef{RunID: "run", NodeID: "job"}})
	if err != nil || result.Kind != runstate.Dispatch || result.Claim != nil || len(result.Bearer) != 0 {
		t.Fatalf("placement change aborted dispatch: %+v %v", result, err)
	}
}

func TestRemoteExpansionReplayRetainsCurrentJobStateAndEmptyBody(t *testing.T) {
	job := executionWireFixture()
	job.Status, job.Outcome = "done", "success"
	var declaration nodewire.JobSpec
	if err := json.Unmarshal(job.Spec, &declaration); err != nil {
		t.Fatal(err)
	}
	f := &ownerOperationWire{expansion: controllerwire.ExpansionAccepted{
		SourceGeneration: 2, State: "accepted", BodyHash: "hash", Replayed: true,
		Jobs: []controllerwire.ExpandedJob{{Job: declaration, SpecHash: job.SpecHash, Execution: job.Execution, Current: job}},
	}}
	submission := store.ExpansionSubmission{Source: runspec.NodeRef{RunID: "run", NodeID: "source"}, SourceGeneration: 2, Body: json.RawMessage(`{"jobs":[]}`)}
	got, err := (&RemoteOwnerStore{Controller: f}).AcceptExpansion(t.Context(), submission)
	if err != nil || !got.Replayed || len(got.Nodes) != 1 || got.Nodes[0].Status != runstate.StatusDone || got.Nodes[0].Outcome != runstate.NodeSuccess || got.Nodes[0].StateSeq != 11 || !bytes.Equal(f.submission.Body, submission.Body) {
		t.Fatalf("expansion reset accepted state: %+v, %v", got, err)
	}
	f.expansion.Jobs = nil
	got, err = (&RemoteOwnerStore{Controller: f}).AcceptExpansion(t.Context(), submission)
	if err != nil || got.State != runstate.ExpansionAccepted || len(got.Nodes) != 0 {
		t.Fatalf("empty expansion: %+v, %v", got, err)
	}
	f.expansion.SourceGeneration++
	if _, err := (&RemoteOwnerStore{Controller: f}).AcceptExpansion(t.Context(), submission); err == nil {
		t.Fatal("accepted changed source fence")
	}
}

func TestRemoteOperationsPreserveTransportErrors(t *testing.T) {
	sentinel := errors.New("controller unavailable")
	f := &ownerOperationWire{err: sentinel}
	remote := &RemoteOwnerStore{Controller: f}
	if _, err := remote.ReconcileNode(t.Context(), store.ReconcileRequest{Ref: runspec.NodeRef{RunID: "r", NodeID: "n"}}); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	if _, err := remote.AcceptExpansion(t.Context(), store.ExpansionSubmission{Source: runspec.NodeRef{RunID: "r", NodeID: "n"}, Failure: &store.ExpansionFailure{Code: apierr.SDKError, MaskedError: "masked"}}); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	if f.submission.Failure == nil || f.submission.Failure.Message != "masked" {
		t.Fatal("lost structured expansion failure")
	}
}

func TestRemoteReconciliationPreservesResultSource(t *testing.T) {
	job := executionWireFixture()
	job.Status, job.Outcome = "done", "success"
	source := &controllerwire.MaterializedResultSource{RunID: "previous", JobID: "job", StateSeq: 9}
	key := blob.MaterializedRecordKey("a", "run", "job", 11, "gh:1", blob.RefScope{}, "ci", blob.KindOutput)
	job.OutputRecord = &key
	f := &ownerOperationWire{reconcile: controllerwire.ReconcileResponse{Kind: "materialize", Job: job, Source: &controllerwire.ReuseSource{Policy: "manual_retry", Result: source}}}
	got, err := (&RemoteOwnerStore{Controller: f}).ReconcileNode(t.Context(), store.ReconcileRequest{
		Ref: runspec.NodeRef{RunID: "run", NodeID: "job"}, Policy: runstate.SourceManualRetry,
		Source: &runstate.MaterializeSource{Kind: runstate.SourceManualRetry, Result: &runstate.MaterializedResultSource{Ref: runspec.NodeRef{RunID: "previous", NodeID: "job"}, StateSeq: 9}},
	})
	if err != nil || !reflect.DeepEqual(f.request.Source.Result, source) || got.Source == nil || got.Source.Result == nil || got.Source.Result.StateSeq != 9 || got.Node.OutputRecord == nil || *got.Node.OutputRecord != key {
		t.Fatalf("result identity lost: %+v: %v", got, err)
	}
}

func FuzzRemoteReconciliationPreservesTerminalResult(f *testing.F) {
	f.Add("previous", "source", uint64(9))
	f.Add("", "", uint64(0))
	f.Fuzz(func(t *testing.T, run, job string, sequence uint64) {
		ref := runspec.NodeRef{RunID: runspec.RunID("run-" + hex.EncodeToString([]byte(run))), NodeID: runspec.NodeID("job-" + hex.EncodeToString([]byte(job)))}
		stateSeq := int64(sequence%(1<<62)) + 1
		source := &runstate.MaterializeSource{Kind: runstate.SourceManualRetry, Result: &runstate.MaterializedResultSource{Ref: ref, StateSeq: stateSeq}}
		row := executionWireFixture()
		row.Status, row.Outcome = "done", "success"
		wireSource := &controllerwire.ReuseSource{Policy: string(source.Kind), Result: &controllerwire.MaterializedResultSource{RunID: string(ref.RunID), JobID: string(ref.NodeID), StateSeq: stateSeq}}
		wire := &ownerOperationWire{reconcile: controllerwire.ReconcileResponse{Kind: string(runstate.Materialize), Job: row, Source: wireSource}}
		result, err := (&RemoteOwnerStore{Controller: wire}).ReconcileNode(t.Context(), store.ReconcileRequest{Ref: runspec.NodeRef{RunID: "target", NodeID: runspec.NodeID(row.ID)}, Policy: source.Kind, Source: source, MaterializeOnly: true})
		if err != nil || !reflect.DeepEqual(wire.request.Source, wireSource) || !reflect.DeepEqual(result.Source, source) {
			t.Fatalf("terminal result fence changed: error=%v", err)
		}
		wire.request.Source.Result.StateSeq++
		wireSource.Result.StateSeq++
		if source.Result.StateSeq != stateSeq || result.Source.Result.StateSeq != stateSeq {
			t.Fatal("terminal result projection aliases transport state")
		}
	})
}

func TestRemoteReconciliationAcceptsOneFenceForExecution(t *testing.T) {
	for _, test := range []struct {
		name                string
		duplicate, dispatch bool
		wantError           string
	}{
		{name: "fence alone"},
		{name: "fence plus claim", duplicate: true, wantError: "reconciliation returned two execution awards"},
		{name: "fence on dispatch", dispatch: true, wantError: "nonexecuting reconciliation returned an award"},
	} {
		t.Run(test.name, func(t *testing.T) {
			job := executionWireFixture()
			fence := &controllerwire.ReconcileFence{
				Unit: capability.UnitNode, RunID: "run", JobID: "job", Capability: "private-fence", LeaseExpiresAt: *job.LeaseExpiresAt,
				Binding: capability.Binding{Kind: capability.BindingNode, RunID: "run", NodeID: "job", Holder: job.ClaimedBy, Generation: job.Generation},
			}
			wire := &ownerOperationWire{reconcile: controllerwire.ReconcileResponse{Kind: string(runstate.Execute), Job: job, Fence: fence}}
			if test.duplicate {
				wire.reconcile.Claim = &controllerwire.ClaimedUnit{
					Unit: fence.Unit, RunID: fence.RunID, JobID: fence.JobID, Binding: fence.Binding,
					Capability: "private-claim", LeaseExpiresAt: fence.LeaseExpiresAt,
				}
			}
			if test.dispatch {
				wire.reconcile.Kind = string(runstate.Dispatch)
				wire.reconcile.Job.ClaimedBy = ""
				wire.reconcile.Job.CapabilityPrefix = ""
				wire.reconcile.Job.LeaseExpiresAt = nil
			}
			got, err := (&RemoteOwnerStore{Controller: wire}).ReconcileNode(t.Context(), store.ReconcileRequest{
				Ref: runspec.NodeRef{RunID: "run", NodeID: "job"}, Policy: runstate.SourceNone,
			})
			if test.wantError != "" {
				if err == nil || err.Error() != test.wantError {
					t.Fatalf("got refusal %v, want %q", err, test.wantError)
				}
				return
			}
			if err != nil || got.Kind != runstate.Execute || !reconciledClaimMatches(got) || string(got.Bearer) != fence.Capability || !wire.request.FenceOnly {
				t.Fatalf("valid fence was not adopted: %v", err)
			}
		})
	}
}
