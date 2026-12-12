package runners

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/nodehost"
)

func TestLoopResumeAfterHostReturnsLeavesTheSlotFree(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
		defer cancel()
		var hostCtx context.Context
		var resume func(context.Context)
		claims := 0
		loop := &Loop{
			Config:       LoopConfig{Version: "v1.0.0", MaxConcurrent: 1, Kinds: []capability.UnitKind{capability.UnitNode}},
			CheckVersion: func(context.Context, string) error { return nil },
			Controller: claimFunc(func(context.Context, controllerwire.ClaimRequest) (controllerwire.ClaimResponse, error) {
				claims++
				switch claims {
				case 1:
					return controllerwire.ClaimResponse{Claim: &controllerwire.ClaimedUnit{Unit: capability.UnitNode, UnitID: "first", RunID: "run", JobID: "job", Capability: "private"}}, nil
				case 2:
					// bug: a suspended wait that resumes after Host returned reacquires a slot nothing releases.
					go resume(hostCtx)
				default:
					cancel()
				}
				return controllerwire.ClaimResponse{}, nil
			}),
			Host: hostFunc(func(ctx context.Context, _ controllerwire.ClaimedUnit) error {
				hostCtx, resume = ctx, nodehost.AwaitSlot(ctx)()
				return nil
			}),
		}
		_ = loop.Run(ctx)
		if claims < 3 {
			t.Fatalf("the runner stopped claiming with no unit held: %d claims in 10 minutes, want a third", claims)
		}
	})
}

func TestLoopResumeWithACancelledContextNeverTakesTheSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()
		cancelled, stop := context.WithCancel(t.Context())
		stop()
		polled := make(chan struct{}, 1)
		var claims atomic.Int32
		takenInRound := -1
		loop := &Loop{
			Config:       LoopConfig{Version: "v1.0.0", MaxConcurrent: 1, Kinds: []capability.UnitKind{capability.UnitNode}},
			CheckVersion: func(context.Context, string) error { return nil },
			Controller: claimFunc(func(context.Context, controllerwire.ClaimRequest) (controllerwire.ClaimResponse, error) {
				if claims.Add(1) == 1 {
					return controllerwire.ClaimResponse{Claim: &controllerwire.ClaimedUnit{Unit: capability.UnitNode, UnitID: "first", RunID: "run", JobID: "job", Capability: "private"}}, nil
				}
				select {
				case polled <- struct{}{}:
				default:
				}
				return controllerwire.ClaimResponse{}, nil
			}),
			Host: hostFunc(func(ctx context.Context, _ controllerwire.ClaimedUnit) error {
				defer cancel()
				// safety: a free slot and a cancelled context are both ready, so one round alone could pass by chance.
				for round := range 64 {
					nodehost.AwaitSlot(ctx)()(cancelled)
					select {
					case <-polled:
					default:
					}
					select {
					case <-polled:
					case <-time.After(time.Minute):
						takenInRound = round
						return nil
					}
				}
				return nil
			}),
		}
		_ = loop.Run(ctx)
		if takenInRound >= 0 {
			t.Fatalf("round %d: a resume with a cancelled context took the suspended slot, so the runner stopped claiming", takenInRound)
		}
	})
}

func TestLoopResumeInsideHostReacquiresTheSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
		defer cancel()
		var claims atomic.Int32
		var returned atomic.Bool
		claimedWhileHeld := int32(-1)
		loop := &Loop{
			Config:       LoopConfig{Version: "v1.0.0", MaxConcurrent: 1, Kinds: []capability.UnitKind{capability.UnitNode}},
			CheckVersion: func(context.Context, string) error { return nil },
			Controller: claimFunc(func(context.Context, controllerwire.ClaimRequest) (controllerwire.ClaimResponse, error) {
				if claims.Add(1) == 1 {
					return controllerwire.ClaimResponse{Claim: &controllerwire.ClaimedUnit{Unit: capability.UnitNode, UnitID: "first", RunID: "run", JobID: "job", Capability: "private"}}, nil
				}
				if returned.Load() {
					cancel()
				}
				return controllerwire.ClaimResponse{}, nil
			}),
			Host: hostFunc(func(ctx context.Context, _ controllerwire.ClaimedUnit) error {
				nodehost.AwaitSlot(ctx)()(ctx)
				held := claims.Load()
				time.Sleep(time.Minute)
				claimedWhileHeld = claims.Load() - held
				returned.Store(true)
				return nil
			}),
		}
		_ = loop.Run(ctx)
		if claimedWhileHeld != 0 || !returned.Load() || ctx.Err() == nil || !errors.Is(context.Cause(ctx), context.Canceled) {
			t.Fatalf("claims sent while the resumed unit held its slot = %d; want none, then a claim after it returned", claimedWhileHeld)
		}
	})
}

func TestLocalOwnerChildWaitsLeaveTheBackfilledSlotWithItsOwner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		units, sample := holdRunnerUnits(t, capability.UnitTrigger, 3, true)
		first := <-units
		resumeChild := nodehost.AwaitSlot(first.ctx)()
		second := <-units

		resumeAdmission, stop := nodehost.AdmissionWait(first.ctx)
		if resumeAdmission == nil {
			t.Fatal("first owner's sibling could not suspend for group admission")
		}
		acquired, waitForSlot := resumeAdmission(first.ctx)
		stop()
		if acquired || waitForSlot == nil {
			t.Fatal("unstarted admission did not defer to the backfilled owner")
		}
		waitCtx, cancelWait := context.WithCancel(first.ctx)
		defer cancelWait()
		admissionDone := make(chan struct{})
		go func() {
			waitForSlot(waitCtx)
			close(admissionDone)
		}()
		synctest.Wait()
		select {
		case <-admissionDone:
			t.Fatal("unstarted admission resumed while the second owner held the slot")
		default:
		}

		childDone := make(chan struct{})
		go func() {
			resumeChild(first.ctx)
			for range 3 {
				nodehost.AwaitSlot(first.ctx)()(first.ctx)
			}
			close(childDone)
		}()
		synctest.Wait()
		select {
		case <-childDone:
		default:
			t.Fatal("a child poll could not finish while the sibling waited for the owner slot")
		}

		cancelWait()
		<-admissionDone
		close(first.release)
		synctest.Wait()
		select {
		case <-units:
			t.Fatal("the second owner's slot was released by the first owner")
		default:
		}
		close(second.release)
		third := <-units
		var resume func(context.Context)
		for range 3 {
			resume = nodehost.AwaitSlot(third.ctx)()
			if occupied, _ := sample(); occupied != 0 {
				t.Fatalf("suspended owner holds %d slots, want zero", occupied)
			}
			resume(third.ctx)
			if occupied, _ := sample(); occupied != 1 {
				t.Fatalf("resumed owner holds %d slots, want one", occupied)
			}
		}
		close(third.release)
		synctest.Wait()
		resume(third.ctx)
		if occupied, _ := sample(); occupied != 0 {
			t.Fatalf("late resume left %d slots held after the host returned, want zero", occupied)
		}
	})
}

func TestResumedLocalOwnerCountsAgainstNewClaims(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		units, sample := holdRunnerUnits(t, capability.UnitTrigger, 3, true)
		first := <-units
		resume := nodehost.AwaitSlot(first.ctx)()
		second := <-units
		resumeAdmission, stop := nodehost.AdmissionWait(first.ctx)
		if resumeAdmission == nil {
			t.Fatal("sibling could not suspend for group admission")
		}
		acquired, afterReturn := resumeAdmission(first.ctx)
		stop()
		if acquired || afterReturn == nil {
			t.Fatal("sibling did not return its unstarted claim")
		}
		resume(first.ctx)
		if occupied, limit := sample(); occupied != 1 || limit != 1 {
			t.Errorf("after child resume, occupancy = %d/%d, want 1/1", occupied, limit)
		}

		close(second.release)
		synctest.Wait()
		if occupied, _ := sample(); occupied != 1 {
			t.Errorf("after backfill exited, occupancy = %d, want 1", occupied)
		}
		select {
		case third := <-units:
			close(third.release)
			t.Fatal("third owner was claimed while the first owner was active")
		default:
		}
		afterReturn(first.ctx)
		close(first.release)
		third := <-units
		close(third.release)
	})
}
