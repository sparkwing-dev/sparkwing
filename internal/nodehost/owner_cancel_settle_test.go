package nodehost

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/lease"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

type cancellingMachine struct {
	mu   sync.Mutex
	held int
	stop chan struct{}
}

func (m *cancellingMachine) Acquire(context.Context, wingwire.AdmissionRequest, func(wingwire.Queued)) (Lease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.held++
	return &cancellingLease{machine: m, done: make(chan struct{})}, nil
}

func (m *cancellingMachine) holding() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.held
}

type cancellingLease struct {
	machine *cancellingMachine
	once    sync.Once
	done    chan struct{}
}

func (l *cancellingLease) Token() string { return "cancelling" }

func (l *cancellingLease) Release() error {
	l.once.Do(func() {
		l.machine.mu.Lock()
		l.machine.held--
		l.machine.mu.Unlock()
		close(l.done)
	})
	return nil
}

func (l *cancellingLease) Watch(_ func(wingwire.Evicted), stopped func(wingwire.Cancel)) error {
	select {
	case <-l.machine.stop:
		stopped(wingwire.Cancel{Reason: "run cancellation committed"})
		<-l.done
	case <-l.done:
	}
	return nil
}

type cancelledFirstRead struct {
	NodeTransitionStore
	once   sync.Once
	cancel func()
}

func (s *cancelledFirstRead) ReadNode(ctx context.Context, ref runspec.NodeRef) (runstate.NodeRow, error) {
	first := false
	s.once.Do(func() { first = true; s.cancel() })
	if !first {
		return s.NodeTransitionStore.ReadNode(ctx, ref)
	}
	<-ctx.Done()
	return runstate.NodeRow{}, fmt.Errorf("cannot connect to controller: %w", context.Cause(ctx))
}

func cancelStoredRun(ctx context.Context, t *testing.T, f *storeHostFixture, input NodeInput) {
	t.Helper()
	run, err := f.Tenant.ReadRun(ctx, input.Accepted.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Tenant.TransitionRun(ctx, runstate.RunTransition{RunID: runspec.RunID(input.Accepted.RunID), Actor: runstate.Actor{Kind: runstate.ActorOperator, Authority: run.Request.AuthorityRef}, To: runstate.RunCancelled, Cause: runstate.RunCancel}); err != nil {
		t.Fatal(err)
	}
}

func storedCancellation(t *testing.T, f *storeHostFixture, input NodeInput) runstate.NodeRow {
	t.Helper()
	row, err := f.Tenant.ReadNode(t.Context(), runspec.NodeRef{RunID: runspec.RunID(input.Accepted.RunID), NodeID: runspec.NodeID(input.NodeID)})
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != runstate.StatusDone || row.Outcome != runstate.NodeCancelled || row.FailureReason != string(hosterr.ReasonCancelled) || row.ClaimedBy != "" {
		t.Fatalf("the claimed job settled as %s/%s (%s), claimed by %q; want cancelled and released", row.Status, row.Outcome, row.FailureReason, row.ClaimedBy)
	}
	return row
}

func TestOwnerSettlesAJobItsRunCancelledJustAfterMachineAdmission(t *testing.T) {
	f := newStoreHostFixture(t, nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{ID: "job", Steps: []nodewire.StepSpec{{ID: "body"}}}}})
	input := storedExecutionInput(t, f, &ClaimedNodeHost{})
	machine := &cancellingMachine{stop: make(chan struct{})}
	_, _, deps, processes := executorFixture(t)
	deps.Store = &cancelledFirstRead{NodeTransitionStore: f.Tenant, cancel: func() {
		cancelStoredRun(t.Context(), t, f, input)
		close(machine.stop)
	}}
	executor, err := NewNodeExecutor(deps)
	if err != nil {
		t.Fatal(err)
	}
	host := f.Host
	host.Executor = executor
	host.executionAdmission = ComposeStartGate(f.Tenant, &LocalAdmission{Daemon: machine}, true)
	award, err := f.Tenant.ReadNode(t.Context(), runspec.NodeRef{RunID: runspec.RunID(input.Accepted.RunID), NodeID: runspec.NodeID(input.NodeID)})
	if err != nil {
		t.Fatal(err)
	}
	if err := host.executeAward(t.Context(), t.Context(), RunInput{GrantedRunner: input.GrantedRunner}, input.Accepted, &source.Entry{Engine: input.Engine}, runstate.ReconciledNode{Node: award}, nil); err != nil {
		t.Fatalf("the run's cancellation failed its owner: %v", err)
	}
	storedCancellation(t, f, input)
	if held := machine.holding(); held != 0 || len(*processes) != 0 {
		t.Fatalf("machine admission holds %d after cancellation; %d processes started", held, len(*processes))
	}
}

type cancelledReconcile struct {
	*releaseCounter
	owner      string
	reconciles atomic.Int64
}

func (s *cancelledReconcile) ReconcileNode(ctx context.Context, _ store.ReconcileRequest) (runstate.ReconciledNode, error) {
	s.reconciles.Add(1)
	cancelRun(s.ownerFixture, s.owner, "leaf")
	<-ctx.Done()
	return runstate.ReconciledNode{}, fmt.Errorf("cannot connect to controller: %w", context.Cause(ctx))
}

func (s *cancelledReconcile) ReadSnapshot(ctx context.Context, run string) (store.RunSnapshot, error) {
	if err := context.Cause(ctx); err != nil {
		return store.RunSnapshot{}, fmt.Errorf("cannot connect to controller: %w", err)
	}
	return s.releaseCounter.ReadSnapshot(ctx, run)
}

func cancelRun(state *ownerFixture, owner string, ids ...runspec.NodeID) {
	state.mu.Lock()
	now := time.Now()
	state.snapshot.Run.CancelRequestedAt, state.snapshot.Run.CancelReason = &now, "operator"
	for i := range state.snapshot.Nodes {
		row := &state.snapshot.Nodes[i]
		for _, id := range ids {
			if row.Ref.NodeID == id {
				row.ClaimedBy, row.CapabilityPrefix, row.OwnerCapabilityPrefix = "runner", "claim", owner
				row.CancelRequestedAt, row.CancelReason, row.StateSeq = &now, "operator", row.StateSeq+1
			}
		}
	}
	state.mu.Unlock()
	state.notify()
}

func TestOwnerWaitsForAClaimItsCancellationLeftUnreported(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		state, counter, host, input := fanoutOwner(t, 16, "leaf")
		reconcile := &cancelledReconcile{releaseCounter: counter, owner: input.Owner.CapabilityPrefix}
		host.Store = reconcile
		host.Local = func(runstate.NodeRow) bool { return true }
		host.Executor = ownerNodeFunc(func(context.Context, NodeInput) error {
			t.Error("a cancelled claim started its job")
			return nil
		})
		done := make(chan error, 1)
		go func() { _, err := host.Run(t.Context(), input); done <- err }()
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("the owner exited while its cancelled claim was unsettled: %v", err)
		default:
		}
		state.finishElsewhere("leaf")
		if err := <-done; err != nil {
			t.Fatalf("the owner failed on its run's cancellation: %v", err)
		}
		if got := reconcile.reconciles.Load(); got != 1 {
			t.Fatalf("reconciled the cancelled claim %d times", got)
		}
	})
}

func TestOwnerReleasesMachineAdmissionForRunningAndQueuedJobsOfACancelledRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		state, _, host, input := fanoutOwner(t, 16, "first", "second")
		machine := &queueMachine{capacity: 1}
		host.Local = func(runstate.NodeRow) bool { return true }
		host.executionAdmission = ComposeStartGate(state, &LocalAdmission{Daemon: machine}, true)
		host.Executor = ownerNodeFunc(func(ctx context.Context, node NodeInput) error {
			<-ctx.Done()
			_, err := state.TransitionNode(lease.ExecutionContext(ctx), store.ReportNode{Ref: runspec.NodeRef{RunID: "run", NodeID: runspec.NodeID(node.NodeID)}, Outcome: runstate.NodeCancelled})
			return errors.Join(context.Cause(ctx), err)
		})
		done := make(chan error, 1)
		go func() { _, err := host.Run(t.Context(), input); done <- err }()
		synctest.Wait()
		if held, queued := machine.load(); held != 1 || queued != 1 {
			t.Fatalf("%d running and %d queued, want one job running and one waiting", held, queued)
		}
		cancelRun(state, input.Owner.CapabilityPrefix, "first", "second")
		if err := <-done; err != nil {
			t.Fatalf("the owner failed on its run's cancellation: %v", err)
		}
		for _, id := range []runspec.NodeID{"first", "second"} {
			row, _ := state.ReadNode(t.Context(), runspec.NodeRef{RunID: "run", NodeID: id})
			if row.Outcome != runstate.NodeCancelled {
				t.Fatalf("%s settled as %q, want cancelled", id, row.Outcome)
			}
		}
		if held, queued := machine.load(); held != 0 || queued != 0 {
			t.Fatalf("machine admission still holds %d and queues %d", held, queued)
		}
	})
}

func (m *queueMachine) load() (held, queued int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.held, len(m.queue)
}
