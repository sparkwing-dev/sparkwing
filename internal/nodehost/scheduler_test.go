package nodehost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/secrets"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

const testRunID = "run-sched"

func withHostPolicies() store.Option {
	return store.WithPolicies(func(*store.Store) (store.Policies, error) {
		cipher, err := secrets.NewCipher(make([]byte, secrets.KeySize))
		return store.Policies{Intake: hostIntakePolicy{}, ClaimProfiles: hostEnrollment{}, SessionKeys: cipher}, err
	})
}

func openStore(t *testing.T, opts ...store.Option) *store.Store {
	t.Helper()
	st, err := teststore.Open(t, filepath.Join(t.TempDir(), "state.db"), append([]store.Option{withHostPolicies()}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func deps(ids ...string) []string { return ids }

func TestStoreHostFixtureUsesStoreClock(t *testing.T) {
	now := time.Date(2100, time.January, 1, 0, 0, 0, 0, time.UTC)
	database := openStore(t, teststore.WithClock(func() time.Time { return now }))
	f := newStoreHostFixtureOn(t, database, fanOutDoc(), runspec.Options{})
	if _, err := database.AsOperator().ResolveAuthority(t.Context(), f.Actor.Authority); err != nil {
		t.Fatalf("owner authority differs from its store clock: %v", err)
	}
}

func TestSchedulerRunsADiamondInOrderAndInParallel(t *testing.T) {
	f := newStoreHostFixture(t, nodewire.PlanDoc{Jobs: []nodewire.JobSpec{
		{ID: "d", Needs: deps("b", "c"), Steps: []nodewire.StepSpec{{ID: "body"}}},
		{ID: "b", Needs: deps("a"), Steps: []nodewire.StepSpec{{ID: "body"}}},
		{ID: "c", Needs: deps("a"), Steps: []nodewire.StepSpec{{ID: "body"}}},
		{ID: "a", Steps: []nodewire.StepSpec{{ID: "body"}}},
	}})
	ctx, cancel := context.WithTimeout(t.Context(), limits.DefaultLease)
	defer cancel()
	b, c := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	var order []string
	f.Host.Executor = ownerNodeFunc(func(ctx context.Context, input NodeInput) error {
		mu.Lock()
		order = append(order, input.NodeID)
		mu.Unlock()
		var mine, other chan struct{}
		if input.NodeID == "b" {
			mine, other = b, c
		}
		if input.NodeID == "c" {
			mine, other = c, b
		}
		if mine != nil {
			close(mine)
			select {
			case <-other:
			case <-ctx.Done():
				return context.Cause(ctx)
			}
		}
		return f.report(ctx, input, runstate.NodeSuccess)
	})
	completion, err := f.Host.Run(ctx, f.Input)
	if err != nil || completion.Outcome != "success" {
		t.Fatalf("completion=%+v error=%v", completion, err)
	}
	if len(order) != 4 || order[0] != "a" || order[3] != "d" {
		t.Fatalf("order=%v", order)
	}
	for _, id := range []string{"a", "b", "c", "d"} {
		row, err := f.Tenant.ReadNode(ctx, runspec.NodeRef{RunID: runspec.RunID(f.Accepted.RunID), NodeID: runspec.NodeID(id)})
		if err != nil || row.Status != runstate.StatusDone || row.Outcome != runstate.NodeSuccess {
			t.Errorf("%s row=%+v error=%v", id, row, err)
		}
	}
}

func TestSchedulerPropagatesFailureAsTheDispatcherDoes(t *testing.T) {
	f := newStoreHostFixture(t, nodewire.PlanDoc{Jobs: []nodewire.JobSpec{
		{ID: "build", Steps: []nodewire.StepSpec{{ID: "body"}}},
		{ID: "test", Needs: deps("build"), Steps: []nodewire.StepSpec{{ID: "body"}}},
		{ID: "deploy", Needs: deps("test"), Steps: []nodewire.StepSpec{{ID: "body"}}},
		{ID: "build-recover", OnFailureOf: "build", Steps: []nodewire.StepSpec{{ID: "body"}}},
		{ID: "docs", Steps: []nodewire.StepSpec{{ID: "body"}}},
		{ID: "docs-recover", OnFailureOf: "docs", Steps: []nodewire.StepSpec{{ID: "body"}}},
		{ID: "lint", ContinueOnError: true, Steps: []nodewire.StepSpec{{ID: "body"}}},
		{ID: "after-lint", Needs: deps("lint"), Steps: []nodewire.StepSpec{{ID: "body"}}},
		{ID: "flaky", Steps: []nodewire.StepSpec{{ID: "body"}}},
		{ID: "after-flaky", NeedsIfPresent: deps("flaky", "absent"), Steps: []nodewire.StepSpec{{ID: "body"}}},
		{ID: "maybe", Optional: true, Steps: []nodewire.StepSpec{{ID: "body"}}},
	}})
	var mu sync.Mutex
	ran := map[string]bool{}
	f.Host.Executor = ownerNodeFunc(func(ctx context.Context, input NodeInput) error {
		mu.Lock()
		ran[input.NodeID] = true
		mu.Unlock()
		outcome := runstate.NodeSuccess
		if slices.Contains([]string{"build", "lint", "flaky", "maybe"}, input.NodeID) {
			outcome = runstate.NodeFailed
		}
		return f.report(ctx, input, outcome)
	})
	ctx, cancel := context.WithTimeout(t.Context(), limits.DefaultLease)
	defer cancel()
	completion, err := f.Host.Run(ctx, f.Input)
	if err != nil || completion.Outcome != "failed" {
		t.Fatalf("completion=%+v error=%v", completion, err)
	}
	for id, want := range map[string]runstate.NodeState{"build": runstate.NodeFailed, "test": runstate.NodeCancelled, "deploy": runstate.NodeCancelled, "build-recover": runstate.NodeSuccess, "docs-recover": runstate.NodeSkipped, "after-lint": runstate.NodeSuccess, "after-flaky": runstate.NodeCancelled, "maybe": runstate.NodeFailed} {
		row, err := f.Tenant.ReadNode(ctx, runspec.NodeRef{RunID: runspec.RunID(f.Accepted.RunID), NodeID: runspec.NodeID(id)})
		if err != nil || row.Outcome != want || row.Status != runstate.StatusDone {
			t.Errorf("%s row=%+v error=%v, want %s", id, row, err, want)
		}
	}
	for _, id := range []string{"test", "deploy", "docs-recover", "after-flaky"} {
		if ran[id] {
			t.Errorf("%s ran", id)
		}
	}
}

func TestSchedulerOptionalFailureLeavesTheRunGreen(t *testing.T) {
	f := newStoreHostFixture(t, nodewire.PlanDoc{Jobs: []nodewire.JobSpec{
		{ID: "maybe", Optional: true, Steps: []nodewire.StepSpec{{ID: "body"}}},
		{ID: "after", NeedsIfPresent: deps("absent"), Steps: []nodewire.StepSpec{{ID: "body"}}},
	}})
	f.Host.Executor = ownerNodeFunc(func(ctx context.Context, input NodeInput) error {
		outcome := runstate.NodeSuccess
		if input.NodeID == "maybe" {
			outcome = runstate.NodeFailed
		}
		return f.report(ctx, input, outcome)
	})
	ctx, cancel := context.WithTimeout(t.Context(), limits.DefaultLease)
	defer cancel()
	completion, err := f.Host.Run(ctx, f.Input)
	if err != nil || completion.Outcome != "success" {
		t.Fatalf("completion=%+v error=%v", completion, err)
	}
	row, err := f.Tenant.ReadNode(ctx, runspec.NodeRef{RunID: runspec.RunID(f.Accepted.RunID), NodeID: "after"})
	if err != nil || row.Outcome != runstate.NodeSuccess {
		t.Fatalf("row=%+v error=%v", row, err)
	}
	optional, err := f.Tenant.ReadNode(ctx, runspec.NodeRef{RunID: runspec.RunID(f.Accepted.RunID), NodeID: "maybe"})
	if err != nil || optional.Status != runstate.StatusDone || optional.Outcome != runstate.NodeFailed {
		t.Fatalf("optional row=%+v error=%v", optional, err)
	}
	run, err := f.Tenant.ReadRun(ctx, f.Accepted.RunID)
	if err != nil || run.State != runstate.RunSuccess {
		t.Fatalf("run=%+v error=%v", run, err)
	}
}

func TestSchedulerWritesPendingRowsFromThePlan(t *testing.T) {
	f := newStoreHostFixture(t, nodewire.PlanDoc{Jobs: []nodewire.JobSpec{
		{ID: "base", Requires: []string{"linux"}, Steps: []nodewire.StepSpec{{ID: "body"}}},
		{ID: "gpu", Needs: deps("base"), NeedsIfPresent: deps("extra"), Requires: []string{"gpu", "linux", "big"}, Prefers: []string{"fast"}, Steps: []nodewire.StepSpec{{ID: "body"}}},
	}})
	ctx, cancel := context.WithTimeout(t.Context(), limits.DefaultLease)
	defer cancel()
	snapshot, err := f.Tenant.ReadSnapshot(ctx, f.Accepted.RunID)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range snapshot.Nodes {
		if row.Status != runstate.StatusPending || row.StartedAt != nil {
			t.Errorf("initial row=%+v", row)
		}
		if row.Ref.NodeID == "gpu" {
			var job nodewire.JobSpec
			if err := json.Unmarshal(row.Spec, &job); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(job.Needs, []string{"base"}) || !slices.Equal(job.NeedsIfPresent, []string{"extra"}) || !slices.Equal(row.Execution.Requires.Value, []string{"gpu", "linux", "big"}) || !slices.Equal(row.Execution.Prefers.Value, []string{"fast"}) {
				t.Fatalf("job=%+v execution=%+v", job, row.Execution)
			}
		}
	}
}

func TestSchedulerCancelMidRunFinishesEveryRow(t *testing.T) {
	f := newStoreHostFixture(t, nodewire.PlanDoc{Jobs: []nodewire.JobSpec{
		{ID: "slow", Steps: []nodewire.StepSpec{{ID: "body"}}},
		{ID: "next", Needs: deps("slow"), Steps: []nodewire.StepSpec{{ID: "body"}}},
		{ID: "later", Needs: deps("next"), Steps: []nodewire.StepSpec{{ID: "body"}}},
	}})
	ctx, cancel := context.WithTimeout(t.Context(), limits.DefaultLease)
	defer cancel()
	f.Host.Executor = ownerNodeFunc(func(ctx context.Context, input NodeInput) error {
		if input.NodeID != "slow" {
			return errors.New("downstream body started during cancellation")
		}
		ref := runspec.NodeRef{RunID: runspec.RunID(f.Accepted.RunID), NodeID: runspec.NodeID(input.NodeID)}
		actor := runstate.Actor{Kind: runstate.ActorHolder, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: input.Authority.CapabilityPrefix}, CapabilityPrefix: input.Authority.CapabilityPrefix, NodeFence: runspec.NodeFence{RunID: runspec.RunID(input.Accepted.RunID), NodeID: runspec.NodeID(input.NodeID), Holder: input.Authority.Holder, Generation: input.Generation}}
		started, err := f.State.TransitionNode(ctx, store.StartNode{Ref: ref, Actor: actor, SourceAttempt: new(input.Attempt)})
		if err != nil {
			return err
		}
		if _, err := f.Tenant.TransitionRun(ctx, runstate.RunTransition{RunID: runspec.RunID(f.Accepted.RunID), Actor: f.Control, To: runstate.RunCancelled, Cause: runstate.RunCancel, Reason: "interrupted by SIGINT"}); err != nil {
			return err
		}
		reportCtx, stopReport := context.WithTimeout(context.WithoutCancel(ctx), limits.HeartbeatTimeout)
		defer stopReport()
		_, err = f.State.TransitionNode(reportCtx, store.ReportNode{Ref: ref, Actor: actor, SourceAttempt: new(started.Attempt), Outcome: runstate.NodeCancelled, Result: &runstate.NodeResult{Outcome: runstate.NodeCancelled, Reason: "interrupted by SIGINT"}})
		return err
	})
	completion, err := f.Host.Run(ctx, f.Input)
	if err != nil || completion.Outcome != "cancelled" {
		t.Fatalf("completion=%+v error=%v", completion, err)
	}
	snapshot, err := f.Tenant.ReadSnapshot(ctx, f.Accepted.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Run.State != runstate.RunCancelled || snapshot.Run.CancelReason != "interrupted by SIGINT" || snapshot.Run.FinishedAt == nil {
		t.Fatalf("run=%+v", snapshot.Run)
	}
	for _, row := range snapshot.Nodes {
		if row.Status != runstate.StatusDone || row.Outcome != runstate.NodeCancelled || row.Ref.NodeID != "slow" && row.StartedAt != nil {
			t.Errorf("cancelled row=%+v", row)
		}
	}
}

func TestSchedulerCallerCancellationStopsDownstreamDispatch(t *testing.T) {
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(cause.Error(), func(t *testing.T) {
			f := newStoreHostFixture(t, nodewire.PlanDoc{Jobs: []nodewire.JobSpec{
				{ID: "slow", Steps: []nodewire.StepSpec{{ID: "body"}}},
				{ID: "next", Needs: deps("slow"), Steps: []nodewire.StepSpec{{ID: "body"}}},
			}})
			bounded, stop := context.WithTimeout(t.Context(), limits.DefaultLease)
			defer stop()
			ctx, cancel := context.WithCancelCause(bounded)
			defer cancel(nil)
			f.Host.Executor = ownerNodeFunc(func(ctx context.Context, input NodeInput) error {
				if input.NodeID != "slow" {
					return errors.New("downstream body started after host cancellation")
				}
				cancel(cause)
				return context.Cause(ctx)
			})
			_, err := f.Host.Run(ctx, f.Input)
			if !errors.Is(err, cause) {
				t.Fatalf("error=%v, want %v", err, cause)
			}
			row, err := f.Tenant.ReadNode(bounded, runspec.NodeRef{RunID: runspec.RunID(f.Accepted.RunID), NodeID: "next"})
			if err != nil || row.StartedAt != nil || row.ClaimedBy != "" {
				t.Fatalf("downstream row=%+v error=%v", row, err)
			}
		})
	}
}

func TestSchedulerWithoutAnExecutorFailsLoudly(t *testing.T) {
	f := newStoreHostFixture(t, nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{ID: "a", Steps: []nodewire.StepSpec{{ID: "body"}}}}})
	ctx, cancel := context.WithTimeout(t.Context(), limits.DefaultLease)
	defer cancel()
	_, err := f.Host.Run(ctx, f.Input)
	if err == nil || !strings.Contains(err.Error(), "node host") {
		t.Fatalf("error=%v", err)
	}
	row, err := f.Tenant.ReadNode(ctx, runspec.NodeRef{RunID: runspec.RunID(f.Accepted.RunID), NodeID: "a"})
	if err != nil || row.StartedAt != nil {
		t.Fatalf("row=%+v error=%v", row, err)
	}
}

func TestSchedulerARefusedOutputFailsTheNodeAndDependants(t *testing.T) {
	for _, message := range []string{"output refused", strings.Repeat("upload refused\n", 200<<10)} {
		t.Run(fmt.Sprintf("%d-bytes", len(message)), func(t *testing.T) {
			f := newStoreHostFixture(t, nodewire.PlanDoc{Jobs: []nodewire.JobSpec{
				{ID: "big", ResultStep: "body", Steps: []nodewire.StepSpec{{ID: "body"}}},
				{ID: "after", Needs: deps("big"), Steps: []nodewire.StepSpec{{ID: "body"}}},
			}})
			_, _, dependencies, _ := executorFixture(t)
			dependencies.Store = f.State
			dependencies.Start = func(context.Context, NodeInput, ExecutorActivity) (ExecutorProcess, error) {
				return &executorProcess{plan: f.Accepted.Plan, result: nodewire.RunResult{Outcome: "success", Output: json.RawMessage(`"huge"`)}}, nil
			}
			refused := errors.New(message)
			dependencies.PublishOutput = func(context.Context, NodeInput, json.RawMessage) (*blob.RecordKey, error) { return nil, refused }
			executor, err := NewNodeExecutor(dependencies)
			if err != nil {
				t.Fatal(err)
			}
			f.Host.Executor = executor
			ctx, cancel := context.WithTimeout(t.Context(), limits.DefaultLease)
			defer cancel()
			completion, err := f.Host.Run(ctx, f.Input)
			if err != nil || completion.Outcome != "failed" {
				t.Fatalf("completion=%+v error=%v", completion, err)
			}
			for id, outcome := range map[string]runstate.NodeState{"big": runstate.NodeFailed, "after": runstate.NodeCancelled} {
				row, err := f.Tenant.ReadNode(ctx, runspec.NodeRef{RunID: runspec.RunID(f.Accepted.RunID), NodeID: runspec.NodeID(id)})
				if err != nil || row.Outcome != outcome {
					t.Fatalf("%s row=%+v error=%v", id, row, err)
				}
			}
			events, err := f.Tenant.ReadStateEvents(ctx, f.Accepted.RunID, 0, 100)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, event := range events {
				if event.NodeID != "big" || event.Kind != "job_failed" {
					continue
				}
				var result runstate.NodeResult
				if err := json.Unmarshal(event.Payload, &result); err != nil {
					t.Fatal(err)
				}
				if len(result.MaskedError) > int(limits.ErrorBytes) || !strings.Contains(result.MaskedError, "refused") {
					t.Fatalf("failure has %d bytes: %q", len(result.MaskedError), result.MaskedError)
				}
				found = true
			}
			if !found {
				t.Fatal("output refusal has no committed failure")
			}
		})
	}
}
