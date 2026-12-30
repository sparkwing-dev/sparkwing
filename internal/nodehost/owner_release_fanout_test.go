package nodehost

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

type queueMachine struct {
	mu       sync.Mutex
	capacity int
	held     int
	queue    []chan struct{}
	granted  []string
	requests map[string]wingwire.AdmissionRequest
}

func (m *queueMachine) QueueState(context.Context) (wingwire.QueueState, error) {
	return wingwire.QueueState{Resources: []wingwire.ResourceState{{Key: "cores", Capacity: float64(m.capacity)}}}, nil
}

func (m *queueMachine) Acquire(ctx context.Context, request wingwire.AdmissionRequest, queued func(wingwire.Queued)) (Lease, error) {
	m.mu.Lock()
	if m.requests == nil {
		m.requests = map[string]wingwire.AdmissionRequest{}
	}
	m.requests[request.DisplayRunID] = request
	if m.held < m.capacity && len(m.queue) == 0 {
		m.held++
		m.granted = append(m.granted, request.DisplayRunID)
		m.mu.Unlock()
		return &queueMachineLease{machine: m, done: make(chan struct{})}, nil
	}
	turn := make(chan struct{})
	m.queue = append(m.queue, turn)
	m.mu.Unlock()
	if queued != nil {
		queued(wingwire.Queued{})
	}
	select {
	case <-turn:
		m.mu.Lock()
		m.granted = append(m.granted, request.DisplayRunID)
		m.mu.Unlock()
		return &queueMachineLease{machine: m, done: make(chan struct{})}, nil
	case <-ctx.Done():
		m.mu.Lock()
		defer m.mu.Unlock()
		if i := slices.Index(m.queue, turn); i >= 0 {
			m.queue = slices.Delete(m.queue, i, i+1)
		} else {
			m.handOff()
		}
		return nil, context.Cause(ctx)
	}
}

func (m *queueMachine) handOff() {
	if len(m.queue) == 0 {
		m.held--
		return
	}
	close(m.queue[0])
	m.queue = m.queue[1:]
}

func (m *queueMachine) grants() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.granted)
}

type queueMachineLease struct {
	machine *queueMachine
	once    sync.Once
	done    chan struct{}
}

func (l *queueMachineLease) Token() string { return "queued" }

func (l *queueMachineLease) Release() error {
	l.once.Do(func() {
		l.machine.mu.Lock()
		l.machine.handOff()
		l.machine.mu.Unlock()
		close(l.done)
	})
	return nil
}

func (l *queueMachineLease) Watch(func(wingwire.Cancel)) error {
	<-l.done
	return nil
}

type releaseCounter struct {
	*ownerFixture
	mu        sync.Mutex
	hold      chan struct{}
	inFlight  int
	most      int
	published map[runspec.NodeID]int
}

func (s *releaseCounter) TransitionNode(ctx context.Context, command store.NodeCommand) (runstate.Applied, error) {
	ready, ok := command.(store.ReadyNode)
	if !ok {
		return s.ownerFixture.TransitionNode(ctx, command)
	}
	s.mu.Lock()
	s.inFlight++
	s.most = max(s.most, s.inFlight)
	s.published[ready.Ref.NodeID]++
	hold := s.hold
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.inFlight--
		s.mu.Unlock()
	}()
	select {
	case <-hold:
	case <-ctx.Done():
		return runstate.Applied{}, context.Cause(ctx)
	}
	return s.ownerFixture.TransitionNode(ctx, command)
}

func (s *releaseCounter) counts() (int, map[runspec.NodeID]int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.most, maps.Clone(s.published)
}

func fanoutOwner(t *testing.T, workers int, ids ...string) (*ownerFixture, *releaseCounter, OwnerHost, RunInput) {
	t.Helper()
	state, host, input := newOwnerFixture(t, true)
	state.snapshot.Run.Spec.Resolved.Settings.Options.Workers.Value = workers
	input.Accepted.Spec, _ = json.Marshal(state.snapshot.Run.Spec)
	for _, id := range ids {
		state.snapshot.Nodes = append(state.snapshot.Nodes, runstate.NodeRow{Ref: runspec.NodeRef{RunID: "run", NodeID: runspec.NodeID(id)}, Spec: marshalEventFixture(t, nodewire.JobSpec{ID: id}), Status: runstate.StatusPending, SpecHash: "job"})
	}
	open := make(chan struct{})
	close(open)
	counter := &releaseCounter{ownerFixture: state, hold: open, published: map[runspec.NodeID]int{}}
	host.Store = counter
	host.Decide = store.Decide
	setTestPolicies(&host, func(context.Context, testPolicyName, EvaluationInput, runstate.NodeRow, StorageBinding) (ownerLayerResult, error) {
		return ownerLayerResult{}, nil
	})
	return state, counter, host, input
}

func jobIDs(prefix string, count int) []string {
	ids := make([]string, count)
	for i := range ids {
		ids[i] = fmt.Sprintf("%s%02d", prefix, i)
	}
	return ids
}

func finishPublished(state *ownerFixture, published map[runspec.NodeID]int) {
	for id := range published {
		state.finishElsewhere(id)
	}
}

func TestOwnerReleasesNoMoreJobsAtOnceThanItsWorkers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ids := jobIDs("job", 40)
		state, counter, host, input := fanoutOwner(t, 3, ids...)
		counter.hold = make(chan struct{})
		host.Local = func(runstate.NodeRow) bool { return false }
		done := make(chan error, 1)
		go func() { _, err := host.Run(t.Context(), input); done <- err }()
		synctest.Wait()
		if most, _ := counter.counts(); most != 3 {
			t.Fatalf("the owner held %d ready transitions in flight with workers=3", most)
		}
		close(counter.hold)
		synctest.Wait()
		_, published := counter.counts()
		if len(published) != len(ids) {
			t.Fatalf("published %d of %d ready jobs", len(published), len(ids))
		}
		for id, count := range published {
			if count != 1 {
				t.Fatalf("published %s %d times", id, count)
			}
		}
		finishPublished(state, published)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestOwnerDoesNotPublishAJobCancelledWhileItsReleaseWaited(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		state, counter, host, input := fanoutOwner(t, 1, "first", "second", "third")
		counter.hold = make(chan struct{})
		host.Local = func(runstate.NodeRow) bool { return false }
		done := make(chan error, 1)
		go func() { _, err := host.Run(t.Context(), input); done <- err }()
		synctest.Wait()
		_, published := counter.counts()
		if len(published) != 1 {
			t.Fatalf("published %v with workers=1 while the first release was held", published)
		}
		var waiting runspec.NodeID
		for _, id := range []runspec.NodeID{"first", "second", "third"} {
			if published[id] == 0 {
				waiting = id
				break
			}
		}
		state.mu.Lock()
		for i := range state.snapshot.Nodes {
			if row := &state.snapshot.Nodes[i]; row.Ref.NodeID == waiting {
				now := time.Now()
				row.CancelRequestedAt, row.CancelReason, row.StateSeq = &now, "operator", row.StateSeq+1
			}
		}
		state.mu.Unlock()
		state.notify()
		synctest.Wait()
		close(counter.hold)
		synctest.Wait()
		_, published = counter.counts()
		if published[waiting] != 0 {
			t.Fatalf("published %s after its cancellation committed: %v", waiting, published)
		}
		finishPublished(state, published)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		row, _ := state.ReadNode(t.Context(), runspec.NodeRef{RunID: "run", NodeID: waiting})
		if row.Outcome != runstate.NodeCancelled {
			t.Fatalf("cancelled job finished as %q", row.Outcome)
		}
	})
}

func claimCount(state *ownerFixture) int {
	state.mu.Lock()
	defer state.mu.Unlock()
	count := 0
	for _, entry := range state.trace {
		if entry == "claim" {
			count++
		}
	}
	return count
}

func blockingExecutor(state *ownerFixture, finish <-chan struct{}, started func(string)) ownerNodeFunc {
	return func(ctx context.Context, node NodeInput) error {
		started(node.NodeID)
		select {
		case <-finish:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
		_, err := state.TransitionNode(ctx, store.ReportNode{Ref: runspec.NodeRef{RunID: "run", NodeID: runspec.NodeID(node.NodeID)}, Outcome: runstate.NodeSuccess})
		return err
	}
}

func TestOwnerClaimsNoMoreJobsThanItsMachineCanAdmit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ids := jobIDs("job", 12)
		state, _, host, input := fanoutOwner(t, 16, ids...)
		machine := &queueMachine{capacity: 2}
		host.Local = func(runstate.NodeRow) bool { return true }
		host.executionAdmission = ComposeStartGate(state, &LocalAdmission{Daemon: machine}, true)
		finish := make(chan struct{})
		var mu sync.Mutex
		executed := map[string]int{}
		host.Executor = blockingExecutor(state, finish, func(id string) {
			mu.Lock()
			executed[id]++
			mu.Unlock()
		})
		done := make(chan error, 1)
		go func() { _, err := host.Run(t.Context(), input); done <- err }()
		synctest.Wait()
		if got := claimCount(state); got != 4 {
			t.Fatalf("claimed %d jobs on a machine that admits 2", got)
		}
		close(finish)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if got := claimCount(state); got != len(ids) {
			t.Fatalf("claimed %d times for %d jobs", got, len(ids))
		}
		for _, id := range ids {
			if executed[id] != 1 {
				t.Fatalf("executed %s %d times: %v", id, executed[id], executed)
			}
		}
	})
}

func TestOwnerCancelledWhileJobsWaitForClaimSlotsReturns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		state, _, host, input := fanoutOwner(t, 16, jobIDs("job", 8)...)
		machine := &queueMachine{capacity: 1}
		host.Local = func(runstate.NodeRow) bool { return true }
		host.executionAdmission = ComposeStartGate(state, &LocalAdmission{Daemon: machine}, true)
		host.Executor = blockingExecutor(state, make(chan struct{}), func(string) {})
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { _, err := host.Run(ctx, input); done <- err }()
		synctest.Wait()
		if got := claimCount(state); got != 2 {
			t.Fatalf("claimed %d jobs on a machine that admits 1", got)
		}
		cancel()
		if err := <-done; err == nil {
			t.Fatal("a cancelled owner reported success")
		}
	})
}

func TestSmallRunFinishesWhileALargerRunsJobsWaitForTheSameMachine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		machine := &queueMachine{capacity: 1}
		large, _, largeHost, largeInput := fanoutOwner(t, 16, jobIDs("large", 4)...)
		small, _, smallHost, smallInput := fanoutOwner(t, 16, "small")
		finish := make(chan struct{})
		for _, owner := range []struct {
			state *ownerFixture
			host  *OwnerHost
		}{{large, &largeHost}, {small, &smallHost}} {
			owner.host.Local = func(runstate.NodeRow) bool { return true }
			owner.host.executionAdmission = ComposeStartGate(owner.state, &LocalAdmission{Daemon: machine}, true)
		}
		largeHost.Executor = blockingExecutor(large, finish, func(string) {})
		smallHost.Executor = ownerNodeFunc(func(ctx context.Context, node NodeInput) error {
			_, err := small.TransitionNode(ctx, store.ReportNode{Ref: runspec.NodeRef{RunID: "run", NodeID: runspec.NodeID(node.NodeID)}, Outcome: runstate.NodeSuccess})
			return err
		})
		largeDone, smallDone := make(chan error, 1), make(chan error, 1)
		go func() { _, err := largeHost.Run(t.Context(), largeInput); largeDone <- err }()
		synctest.Wait()
		go func() { _, err := smallHost.Run(t.Context(), smallInput); smallDone <- err }()
		synctest.Wait()
		for range 2 {
			finish <- struct{}{}
			synctest.Wait()
		}
		select {
		case err := <-smallDone:
			if err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatalf("the small run did not finish after two of the larger run's jobs; grants %v", machine.grants())
		}
		grants := machine.grants()
		if len(grants) < 3 || !strings.HasSuffix(grants[2], "/small") {
			t.Fatalf("grants %v, want the small run's job third", grants)
		}
		close(finish)
		if err := <-largeDone; err != nil {
			t.Fatal(err)
		}
	})
}

type pauseGate struct{ resume chan struct{} }

func (p pauseGate) WaitDebugBoundary(ctx context.Context, _ DebugBoundary) error {
	select {
	case <-p.resume:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func addReadyJob(t *testing.T, state *ownerFixture, id string) {
	t.Helper()
	state.mu.Lock()
	state.snapshot.Nodes = append(state.snapshot.Nodes, runstate.NodeRow{Ref: runspec.NodeRef{RunID: "run", NodeID: runspec.NodeID(id)}, Spec: marshalEventFixture(t, nodewire.JobSpec{ID: id}), Status: runstate.StatusPending, SpecHash: "job"})
	state.snapshot.Run.StateSeq++
	state.mu.Unlock()
	state.notify()
}

func TestOwnerPublishesAnIndependentJobWhileAnotherIsPausedBeforeRelease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		state, counter, host, input := fanoutOwner(t, 1, "paused")
		state.snapshot.Run.Spec.Resolved.Settings.Options.Pause.Value.Before.Value = []string{"paused"}
		input.Accepted.Spec, _ = json.Marshal(state.snapshot.Run.Spec)
		pause := pauseGate{resume: make(chan struct{})}
		host.Debug = pause
		host.Local = func(runstate.NodeRow) bool { return false }
		done := make(chan error, 1)
		go func() { _, err := host.Run(t.Context(), input); done <- err }()
		synctest.Wait()
		addReadyJob(t, state, "free")
		synctest.Wait()
		if _, published := counter.counts(); published["free"] != 1 || published["paused"] != 0 {
			t.Fatalf("published %v while one job was paused with workers=1, want only the free job", published)
		}
		close(pause.resume)
		synctest.Wait()
		_, published := counter.counts()
		finishPublished(state, published)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if published["paused"] != 1 {
			t.Fatalf("the paused job was published %d times after it resumed", published["paused"])
		}
	})
}

type retryFollower struct{ *releaseCounter }

func (s retryFollower) ReconcileNode(ctx context.Context, request store.ReconcileRequest) (runstate.ReconciledNode, error) {
	if !request.MaterializeOnly {
		return s.releaseCounter.ReconcileNode(ctx, request)
	}
	row, err := s.ReadNode(ctx, request.Ref)
	if row.Status == runstate.StatusDone {
		return runstate.ReconciledNode{Kind: runstate.KeepTerminal, Node: row}, err
	}
	return runstate.ReconciledNode{Kind: runstate.WaitHolder, Node: row}, err
}

func TestOwnerPublishesAnIndependentJobWhileARetryFollowsAnotherExecutor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		state, counter, host, input := fanoutOwner(t, 1, "followed")
		state.snapshot.Run.Retry = &runstate.RetrySelection{Mode: "failed", Results: map[string]runstate.MaterializedResultSource{
			"followed": {Ref: runspec.NodeRef{RunID: "source", NodeID: "followed"}, StateSeq: 1},
		}}
		host.Store = retryFollower{counter}
		host.Local = func(runstate.NodeRow) bool { return false }
		done := make(chan error, 1)
		go func() { _, err := host.Run(t.Context(), input); done <- err }()
		synctest.Wait()
		addReadyJob(t, state, "free")
		synctest.Wait()
		if _, published := counter.counts(); published["free"] != 1 || published["followed"] != 0 {
			t.Fatalf("published %v while a retry followed another executor with workers=1, want only the free job", published)
		}
		state.finishElsewhere("followed")
		state.finishElsewhere("free")
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}
