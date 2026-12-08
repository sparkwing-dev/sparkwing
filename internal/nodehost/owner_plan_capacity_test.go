package nodehost

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

type planReleaseCounter struct {
	*hostState
	refused atomic.Int64
	granted atomic.Int64
	probes  atomic.Int64
	respond chan struct{}
	delayed atomic.Bool
}

func (s *planReleaseCounter) TransitionNode(ctx context.Context, command store.NodeCommand) (runstate.Applied, error) {
	if _, ready := command.(store.ReadyNode); ready {
		if err := s.delay(ctx); err != nil {
			return runstate.Applied{}, err
		}
	}
	result, err := s.hostState.TransitionNode(ctx, command)
	if _, ready := command.(store.ReadyNode); ready && err == nil {
		if result.Waiting {
			s.refused.Add(1)
		} else {
			s.granted.Add(1)
		}
	}
	return result, err
}

func (s *planReleaseCounter) ReleaseEvaluation(ctx context.Context, ref runspec.NodeRef, owner runstate.Actor) (runstate.Applied, error) {
	if err := s.delay(ctx); err != nil {
		return runstate.Applied{}, err
	}
	return s.hostState.ReleaseEvaluation(ctx, ref, owner)
}

func (s *planReleaseCounter) delay(ctx context.Context) error {
	if !s.delayed.Load() {
		return nil
	}
	s.probes.Add(1)
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-s.respond:
		return nil
	}
}

func occupyPlanGroup(t *testing.T, holder *storeHostFixture) {
	t.Helper()
	grant, err := holder.Tenant.MayStart(t.Context(), runstate.CapacityBinding{RunID: holder.Input.RunID, Generation: int64(holder.Actor.Owner.Generation)}, holder.Actor)
	if err != nil || grant.Kind != runstate.AcquireGranted {
		t.Fatalf("acquire plan capacity: %+v, %v", grant, err)
	}
}

func TestOwnerSharesRetriesForPlanCapacity(t *testing.T) {
	for _, width := range []int{1, 16} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				holder := newStoreHostFixture(t, planGrouped("global", "queue", "hold"))
				waiter := newStoreHostFixtureOn(t, holder.Store, planGrouped("global", "queue", jobIDs("job", width)...), runspec.Options{})
				occupyPlanGroup(t, holder)
				counter := &planReleaseCounter{hostState: waiter.State, respond: make(chan struct{})}
				waiter.Host.Store = counter
				waiter.Host.Local = func(runstate.NodeRow) bool { return false }
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan error, 1)
				go func() {
					_, err := waiter.Host.Run(ctx, waiter.Input)
					done <- err
				}()
				defer func() {
					cancel()
					if err := <-done; !errors.Is(err, context.Canceled) {
						t.Errorf("stop owner: %v", err)
					}
				}()
				synctest.Wait()
				initial := counter.refused.Load()
				if initial < 1 || initial > int64(width) {
					t.Fatalf("initial refusals for %d jobs: %d", width, initial)
				}
				counter.delayed.Store(true)
				time.Sleep(3 * time.Second)
				synctest.Wait()
				if probes := counter.probes.Load(); probes != 1 {
					t.Fatalf("started %d capacity checks before the first reply", probes)
				}
				close(counter.respond)
				synctest.Wait()
				time.Sleep(501 * time.Millisecond)
				synctest.Wait()
				const probesAfterReply = 6
				if probes := counter.probes.Load(); probes != probesAfterReply {
					t.Fatalf("made %d capacity checks for %d queued jobs", probes, width)
				}
				if counter.refused.Load() != initial+probesAfterReply || counter.granted.Load() != 0 {
					t.Fatalf("unexpected release attempts while the plan was queued: refusals=%d releases=%d", counter.refused.Load(), counter.granted.Load())
				}

				ref := runspec.NodeRef{RunID: runspec.RunID(holder.Input.RunID), NodeID: "hold"}
				if _, err := holder.Tenant.TransitionNode(t.Context(), store.CancelNode{Ref: ref, Actor: holder.Actor}); err != nil {
					t.Fatal(err)
				}
				if _, err := holder.Tenant.FinishRunAndUnit(t.Context(), runstate.FinishRunRequest{Unit: holder.Actor.Owner, Transition: runstate.RunCompletion{RunID: ref.RunID, Actor: holder.Actor, Cause: runstate.RunFinish}}); err != nil {
					t.Fatal(err)
				}
				time.Sleep(99 * time.Millisecond)
				synctest.Wait()
				if got := counter.granted.Load(); got != int64(width) {
					t.Fatalf("released %d of %d jobs within one poll of the other run finishing", got, width)
				}
			})
		})
	}
}

func TestRunCancellationWakesDeferredExpansions(t *testing.T) {
	for _, notify := range []bool{false, true} {
		t.Run(fmt.Sprintf("notify=%t", notify), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				holder := newStoreHostFixture(t, planGrouped("global", "queue", "hold"))
				plan := planGrouped("global", "queue", "first", "second")
				for i := range plan.Jobs {
					plan.Jobs[i].Closures.Generate = []string{plan.Jobs[i].ID + "-group"}
				}
				waiter := newStoreHostFixtureOn(t, holder.Store, plan, runspec.Options{})
				occupyPlanGroup(t, holder)
				_, err := teststore.SQL(t, holder.Store).ExecContext(t.Context(), "UPDATE nodes SET status='done',outcome='memoized',finished_at=1,expansion='expected' WHERE run_id=?", waiter.Input.RunID)
				if err != nil {
					t.Fatal(err)
				}
				counter := &planReleaseCounter{hostState: waiter.State, respond: make(chan struct{})}
				waiter.Host.Store = counter
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				go func() {
					result, err := waiter.Host.Run(ctx, waiter.Input)
					if err == nil && result.Outcome != string(runstate.RunCancelled) {
						err = fmt.Errorf("cancelled run returned %q", result.Outcome)
					}
					done <- err
				}()
				synctest.Wait()
				counter.delayed.Store(true)
				time.Sleep(waiterPoll)
				synctest.Wait()
				if got := counter.probes.Load(); got != 1 {
					t.Fatalf("expected one pending capacity check, got %d", got)
				}
				_, err = waiter.Tenant.TransitionRun(t.Context(), runstate.RunTransition{RunID: runspec.RunID(waiter.Input.RunID), Actor: waiter.Control, To: runstate.RunCancelled, Cause: runstate.RunCancel})
				if err != nil {
					t.Fatal(err)
				}
				if notify {
					waiter.State.notify()
				} else {
					close(counter.respond)
				}
				synctest.Wait()
				select {
				case err := <-done:
					if err != nil {
						t.Fatal(err)
					}
				default:
					t.Fatal("owner kept waiting for plan capacity after cancellation")
				}
			})
		})
	}
}

func TestWithdrawnReleaseCannotSupersedeAnotherRun(t *testing.T) {
	for _, approval := range []bool{false, true} {
		t.Run(fmt.Sprintf("approval=%t", approval), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				queue := planGrouped("global", "queue", "hold")
				queue.Concurrency[0].Group = "barrier"
				barrier := newStoreHostFixture(t, queue)
				deploy := planGrouped("global", "cancel_others", "work")
				deploy.Concurrency[0].Group = "deploy"
				running := newStoreHostFixtureOn(t, barrier.Store, deploy, runspec.Options{})
				occupyPlanGroup(t, barrier)
				occupyPlanGroup(t, running)

				plan := planGrouped("global", "queue", "withdrawn", "paused")
				if approval {
					plan.Jobs[0].Steps = nil
					plan.Jobs[0].Approval = &nodewire.ApprovalSpec{Message: "Deploy?"}
				}
				plan.Concurrency[0].Group = "barrier"
				plan.Concurrency = append(plan.Concurrency, deploy.Concurrency[0])
				var options runspec.Options
				options.Pause.Set, options.Pause.Value.Before.Set = true, true
				options.Pause.Value.Before.Value = []string{"paused"}
				waiter := newStoreHostFixtureOn(t, barrier.Store, plan, options)
				waiter.Host.Debug = pauseGate{resume: make(chan struct{})}
				waiter.Host.Local = func(runstate.NodeRow) bool { return false }
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan error, 1)
				go func() {
					defer close(done)
					_, err := waiter.Host.Run(ctx, waiter.Input)
					done <- err
				}()
				defer func() {
					cancel()
					<-done
				}()
				synctest.Wait()

				ref := runspec.NodeRef{RunID: runspec.RunID(waiter.Input.RunID), NodeID: "withdrawn"}
				if _, err := waiter.Tenant.TransitionNode(t.Context(), store.CancelNode{Ref: ref, Actor: waiter.Control}); err != nil {
					t.Fatal(err)
				}
				hold := runspec.NodeRef{RunID: runspec.RunID(barrier.Input.RunID), NodeID: "hold"}
				if _, err := barrier.Tenant.TransitionNode(t.Context(), store.CancelNode{Ref: hold, Actor: barrier.Actor}); err != nil {
					t.Fatal(err)
				}
				if _, err := barrier.Tenant.FinishRunAndUnit(t.Context(), runstate.FinishRunRequest{Unit: barrier.Actor.Owner, Transition: runstate.RunCompletion{RunID: hold.RunID, Actor: barrier.Actor, Cause: runstate.RunFinish}}); err != nil {
					t.Fatal(err)
				}
				time.Sleep(waiterPoll)
				synctest.Wait()
				select {
				case err := <-done:
					t.Fatalf("withdrawing one job stopped the owner of a paused sibling: %v", err)
				default:
				}
				run, err := running.Tenant.ReadRun(t.Context(), running.Input.RunID)
				if err != nil {
					t.Fatal(err)
				}
				if run.CancelRequestedAt != nil {
					t.Fatalf("withdrawn release superseded another run: %s", run.CancelReason)
				}
			})
		})
	}
}
