package nodehost

import (
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

func TestARunIsPreparedOnceItsPlanIsAcceptedAndBeforeItsJobsQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		state, _, host, input := fanoutOwner(t, 16, "job")
		machine := &queueMachine{capacity: 1, held: 1}
		host.Local = func(runstate.NodeRow) bool { return true }
		host.executionAdmission = ComposeStartGate(state, &LocalAdmission{Daemon: machine}, true)
		finish := make(chan struct{})
		host.Executor = blockingExecutor(state, finish, func(string) {})
		var prepared atomic.Int32
		done := make(chan error, 1)
		go func() {
			_, err := host.Run(WithPrepared(t.Context(), func() { prepared.Add(1) }), input)
			done <- err
		}()
		synctest.Wait()
		if _, queued := machine.load(); queued != 1 || prepared.Load() != 1 {
			t.Fatalf("%d jobs queued and prepared called %d times, want 1 and 1", queued, prepared.Load())
		}
		machine.mu.Lock()
		machine.handOff()
		machine.mu.Unlock()
		close(finish)
		time.Sleep(time.Minute)
		if err := <-done; err != nil || prepared.Load() != 1 {
			t.Fatalf("run ended with %v after %d prepared calls", err, prepared.Load())
		}
	})
}

func TestARunIsNotPreparedBeforeItsPlanIsAccepted(t *testing.T) {
	state, host, input := newOwnerFixture(t, false)
	calls := 0
	ctx := WithPrepared(t.Context(), func() {
		calls++
		snapshot, err := state.ReadSnapshot(t.Context(), input.RunID)
		if err != nil || snapshot.Run.Spec == nil {
			t.Errorf("prepared with accepted=%t: %v", snapshot.Run.Spec != nil, err)
		}
	})
	if _, err := host.Run(ctx, input); err != nil || calls != 1 {
		t.Fatalf("run ended with %v after %d prepared calls", err, calls)
	}
}
