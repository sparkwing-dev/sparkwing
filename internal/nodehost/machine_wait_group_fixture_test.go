package nodehost

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

// CheckMachineWaitGroupHandoff hosts two runs through the supplied runner on one store. Each
// run's only job needs the capacity-one global group "db", and another holder occupies the
// machine's only core, so the first job takes the group permit and queues for the core. Once the
// core is free both jobs must succeed. It reports whether the runner hosted the second run while
// the first job waited.
func CheckMachineWaitGroupHandoff(t *testing.T, host func(context.Context, func(context.Context) error, func(context.Context) error) error) (secondHostedWhileWaiting bool) {
	t.Helper()
	plan := capacityPlan("queue", 0, "job")
	now := time.Now()
	first := newStoreHostFixture(t, plan, teststore.WithClock(func() time.Time { return now }))
	second := newStoreHostFixtureOn(t, first.Store, plan, runspec.Options{})
	machine := &queueMachine{capacity: 1, held: 1}
	for _, f := range []*storeHostFixture{first, second} {
		f.Host.executionAdmission = ComposeStartGate(f.Tenant, &LocalAdmission{Daemon: machine}, true)
		f.Host.Executor = ownerNodeFunc(func(ctx context.Context, input NodeInput) error {
			return f.report(ctx, input, runstate.NodeSuccess)
		})
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()
		secondHosted := make(chan struct{})
		runFirst := func(ctx context.Context) error {
			_, err := first.Host.Run(ctx, first.Input)
			return err
		}
		runSecond := func(ctx context.Context) error {
			close(secondHosted)
			_, err := second.Host.Run(ctx, second.Input)
			return err
		}
		done := make(chan error, 1)
		go func() { done <- host(ctx, runFirst, runSecond) }()
		synctest.Wait()
		if held, queued := machine.load(); held != 1 || queued != 1 {
			t.Fatalf("%d held and %d queued, want the first job queued behind another holder", held, queued)
		}
		select {
		case <-secondHosted:
			secondHostedWhileWaiting = true
		default:
		}
		machine.mu.Lock()
		machine.handOff()
		machine.mu.Unlock()
		if err := <-done; err != nil {
			t.Errorf("runner: %v", err)
		}
		for _, f := range []*storeHostFixture{first, second} {
			if row := capacityRow(t, f, "job"); row.Outcome != runstate.NodeSuccess {
				t.Errorf("run %s job: status=%s outcome=%q attempt=%d", f.Input.RunID, row.Status, row.Outcome, row.Attempt)
			}
		}
	})
	return secondHostedWhileWaiting
}
