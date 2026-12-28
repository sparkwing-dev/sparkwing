package nodehost

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func TestARunHoldsNoRunSlotWhileItsOnlyJobWaitsForTheMachine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		state, _, host, input := fanoutOwner(t, 16, "job")
		machine := &queueMachine{capacity: 1, held: 1}
		host.Local = func(runstate.NodeRow) bool { return true }
		host.executionAdmission = ComposeStartGate(state, &LocalAdmission{Daemon: machine}, true)
		finish := make(chan struct{})
		host.Executor = blockingExecutor(state, finish, func(string) {})
		var suspended, resumed atomic.Int32
		ctx := WithMachineWaitSlot(t.Context(), func() func(context.Context) {
			suspended.Add(1)
			return func(context.Context) { resumed.Add(1) }
		})
		done := make(chan error, 1)
		go func() { _, err := host.Run(ctx, input); done <- err }()
		synctest.Wait()
		if held, queued := machine.load(); held != 1 || queued != 1 {
			t.Fatalf("%d held and %d queued, want the job queued behind another holder", held, queued)
		}
		if got := suspended.Load() - resumed.Load(); got != 1 {
			t.Fatalf("run slot suspended %d and resumed %d times while the run's only job waited, want it given up", suspended.Load(), resumed.Load())
		}
		machine.mu.Lock()
		machine.handOff()
		machine.mu.Unlock()
		synctest.Wait()
		if got := suspended.Load() - resumed.Load(); got != 0 {
			t.Fatalf("run slot suspended %d and resumed %d times once the job was admitted, want it held again", suspended.Load(), resumed.Load())
		}
		close(finish)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestLastAdmissionReleaseGivesUpSlotForWaitingSibling(t *testing.T) {
	suspended := false
	ctx := WithMachineWaitSlot(t.Context(), func() func(context.Context) {
		suspended = true
		return func(context.Context) { suspended = false }
	})
	holders := runSlotHoldersIn(withRunSlotHolders(ctx))
	holders.jobAdmitted(ctx)
	holders.jobQueued(ctx)
	if suspended {
		t.Fatal("run gave up its slot with one job still running")
	}
	holders.jobReleased(ctx)
	if !suspended {
		t.Fatal("run kept its slot after its last running job finished with a sibling waiting")
	}
	holders.jobAdmitted(ctx)
	if suspended {
		t.Fatal("an immediately granted sibling started without resuming its run")
	}
	holders.jobReleased(ctx)
	holders.jobLeftQueue(ctx, false)
	if suspended {
		t.Fatal("run kept its slot suspended after its last wait ended")
	}
}

func TestBurstOwnerGivesUpSlotWhileProbingForCores(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		machine := newFakeMachine(1, 1)
		admission := LocalAdmission{Daemon: machine}
		var suspended atomic.Bool
		ctx := withRunSlotHolders(WithMachineWaitSlot(t.Context(), func() func(context.Context) {
			suspended.Store(true)
			return func(context.Context) { suspended.Store(false) }
		}))
		leftReady := make(chan struct{})
		done := make(chan error, 1)
		go func() { done <- admission.awaitJobFits(ctx, wingwire.HostResources{Cores: 1}, leftReady) }()
		<-machine.polled
		synctest.Wait()
		if !suspended.Load() {
			t.Fatal("burst run kept its runner slot while waiting for a core")
		}
		close(leftReady)
		if err := <-done; err != nil || suspended.Load() {
			t.Fatalf("burst wait ended with slot suspended=%t, err=%v", suspended.Load(), err)
		}
	})
}

func TestCancelledSlotResumeLeavesTheNextAdmissionAbleToResume(t *testing.T) {
	cancelled, cancel := context.WithCancel(t.Context())
	defer cancel()
	held := true
	ctx := WithMachineWaitSlot(t.Context(), func() func(context.Context) {
		held = false
		return func(resuming context.Context) {
			held = true
			if resuming == cancelled {
				cancel()
			}
		}
	})
	holders := runSlotHoldersIn(withRunSlotHolders(ctx))
	holders.jobQueued(ctx)
	holders.jobLeftQueue(cancelled, true)
	holders.jobReleased(cancelled)
	if held {
		t.Fatal("a cancelled resume retained the runner slot")
	}
	holders.jobAdmitted(ctx)
	if !held {
		t.Fatal("the next live sibling started without resuming the slot")
	}
}
