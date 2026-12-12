package nodehost

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

type queueFirstPermit struct {
	CapacityStore
	queued bool
}

func (s *queueFirstPermit) MayStart(ctx context.Context, binding runstate.CapacityBinding, actor runstate.Actor) (runstate.AcquireSlotResponse, error) {
	if !s.queued {
		s.queued = true
		return runstate.AcquireSlotResponse{Kind: runstate.AcquireQueued}, nil
	}
	return s.CapacityStore.MayStart(ctx, binding, actor)
}

func TestOwnerSlotWaitSurvivesClaimReturnAndEndsOnRunCancellation(t *testing.T) {
	f := newStoreHostFixture(t, capacityPlan("queue", 0, "job"))
	f.Host.Lease.Interval = time.Second
	f.Host.Lease.Lease = 4 * time.Second
	f.Host.executionAdmission = ComposeStartGate(&queueFirstPermit{CapacityStore: f.Tenant}, nil, false)
	f.Host.Executor = ownerNodeFunc(func(context.Context, NodeInput) error {
		t.Error("returned job executed before inventory became available")
		return nil
	})
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithTimeout(t.Context(), 30*time.Second)
		defer stop()
		claimEnded := make(chan (<-chan struct{}), 1)
		waitEnded := make(chan struct{})
		ctx = WithAdmissionWait(ctx, func() (ResumeAdmission, func()) {
			return func(claim context.Context) (bool, func(context.Context)) {
				return false, func(wait context.Context) {
					claimEnded <- claim.Done()
					<-wait.Done()
					close(waitEnded)
				}
			}, func() {}
		})
		done := make(chan error, 1)
		go func() { _, err := f.Host.Run(ctx, f.Input); done <- err }()
		select {
		case claim := <-claimEnded:
			select {
			case <-claim:
			case <-ctx.Done():
				t.Fatal("returned node lease stayed live")
			}
		case err := <-done:
			t.Fatalf("owner exited before returning the job: %v", err)
		case <-ctx.Done():
			t.Fatal("owner never returned the job")
		}
		synctest.Wait()
		select {
		case <-waitEnded:
			t.Fatal("returning the node lease ended the live owner's slot wait")
		default:
		}
		_, err := f.Tenant.TransitionRun(ctx, runstate.RunTransition{RunID: runspec.RunID(f.Input.RunID), Actor: f.Control, To: runstate.RunCancelled, Cause: runstate.RunCancel})
		if err != nil {
			t.Fatal(err)
		}
		f.State.notify()
		if err := <-done; err != nil {
			t.Fatalf("cancelled owner failed to finish while inventory was occupied: %v", err)
		}
		row := capacityRow(t, f, "job")
		run, err := f.Tenant.ReadRun(ctx, f.Input.RunID)
		if err != nil || row.Attempt != 0 || row.Outcome != runstate.NodeCancelled || run.State != runstate.RunCancelled || run.FinishedAt == nil {
			t.Fatalf("job attempt=%d outcome=%s, run=%s finished=%t, error=%v", row.Attempt, row.Outcome, run.State, run.FinishedAt != nil, err)
		}
	})
}

func TestReturnedOwnerSlotWaitEndsWhenTheJobSettles(t *testing.T) {
	for _, settlement := range []string{"node cancelled", "claimed elsewhere", "queue timeout"} {
		t.Run(settlement, func(t *testing.T) {
			plan := capacityPlan("queue", 0, "job")
			plan.ClaimWaitMS = new(int64(60_000))
			now := time.Now()
			var elapsed atomic.Int64
			f := newStoreHostFixture(t, plan, teststore.WithClock(func() time.Time {
				return now.Add(time.Duration(elapsed.Load()))
			}))
			f.Host.executionAdmission = ComposeStartGate(&queueFirstPermit{CapacityStore: f.Tenant}, nil, false)
			f.Host.Executor = ownerNodeFunc(func(context.Context, NodeInput) error {
				t.Error("the owner executed the returned claim")
				return nil
			})

			synctest.Test(t, func(t *testing.T) {
				observed := make(chan struct{}, 1)
				f.Host.Project = func(snapshot store.RunSnapshot) (store.ScheduleSnapshot, error) {
					if row, ok := ownerNode(snapshot, "job"); ok && row.Status == runstate.StatusDone {
						select {
						case observed <- struct{}{}:
						default:
						}
					}
					return snapshot.Scheduling()
				}
				ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
				defer cancel()
				waiting := make(chan struct{})
				ctx = WithAdmissionWait(ctx, func() (ResumeAdmission, func()) {
					return func(context.Context) (bool, func(context.Context)) {
						return false, func(wait context.Context) {
							close(waiting)
							if settlement == "claimed elsewhere" {
								// safety: exercise a snapshot refresh before the callback starts waiting.
								select {
								case <-observed:
								case <-ctx.Done():
									return
								}
							}
							<-wait.Done()
						}
					}, func() {}
				})
				done := make(chan error, 1)
				go func() { _, err := f.Host.Run(ctx, f.Input); done <- err }()
				select {
				case <-waiting:
				case err := <-done:
					t.Fatalf("owner failed before returning the job: %v", err)
				case <-ctx.Done():
					t.Fatal("owner never returned the job")
				}
				row := capacityRow(t, f, "job")
				if row.ClaimedBy != "" || row.Attempt != 0 || row.Status != runstate.StatusPending {
					t.Fatalf("job was not returned unstarted: %+v", row)
				}

				var want runstate.NodeState
				switch settlement {
				case "node cancelled":
					if _, err := f.State.TransitionNode(ctx, store.CancelNode{Ref: row.Ref, Actor: f.Control}); err != nil {
						t.Fatal(err)
					}
					want = runstate.NodeCancelled
				case "claimed elsewhere":
					_, input := claimRemote(t, f, "job")
					if err := f.report(ctx, input, runstate.NodeSuccess); err != nil {
						t.Fatal(err)
					}
					want = runstate.NodeSuccess
				case "queue timeout":
					elapsed.Store(int64(time.Minute))
					if _, err := f.Store.AsOperator().ReapUnits(ctx, 10); err != nil {
						t.Fatal(err)
					}
					want = runstate.NodeFailed
				}
				row = capacityRow(t, f, "job")
				if row.Status != runstate.StatusDone || row.Outcome != want {
					t.Fatalf("job did not settle: status=%s outcome=%s reason=%s", row.Status, row.Outcome, row.FailureReason)
				}
				if settlement == "queue timeout" && row.FailureReason != store.FailureQueueTimeout {
					t.Fatalf("job failed with %q, want queue timeout", row.FailureReason)
				}
				f.State.notify()
				if err := <-done; err != nil {
					t.Fatalf("owner did not finish with a terminal job while inventory was occupied: %v", err)
				}
				run, err := f.Tenant.ReadRun(ctx, f.Input.RunID)
				if err != nil || run.FinishedAt == nil {
					t.Fatalf("run did not finish: %v", err)
				}
			})
		})
	}
}
