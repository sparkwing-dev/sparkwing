package launcher

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"k8s.io/apimachinery/pkg/runtime"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"

	ktesting "k8s.io/client-go/testing"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func TestLauncherPreparationTransportRequiresRetainedFence(t *testing.T) {
	fence := capability.LeaseRef{Kind: capability.UnitPlan, ID: "run", Holder: "launcher", Generation: 1}
	for _, retained := range []bool{false, true} {
		wire := launcherWireFake{sync: func(_ context.Context, request controllerwire.LauncherSyncRequest) (controllerwire.LauncherSyncResponse, error) {
			if len(request.Observed) != 0 || len(request.Preparing) != 1 || request.Preparing[0] != fence {
				t.Fatalf("incorrect preparation request: %+v", request)
			}
			result := controllerwire.LauncherSyncResponse{}
			if retained {
				result.Prepared = []controllerwire.LauncherPreparation{{LeaseRef: fence, ExpiresAt: time.Now().Add(time.Minute)}}
			}
			return result, nil
		}}
		control, err := NewControllerControl(wire, controllerwire.ClaimRequest{RunnerVersion: "dev", Kinds: []capability.UnitKind{capability.UnitPlan}})
		if err != nil {
			t.Fatal(err)
		}
		_, err = control.Prepare(t.Context(), []capability.LeaseRef{fence})
		if (err == nil) != retained {
			t.Fatalf("retained=%v error=%v", retained, err)
		}
	}
}

func TestLauncherPreparationTransportRequiresDeadline(t *testing.T) {
	fence := capability.LeaseRef{Kind: capability.UnitPlan, ID: "run", Holder: "launcher", Generation: 1}
	wire := launcherWireFake{sync: func(context.Context, controllerwire.LauncherSyncRequest) (controllerwire.LauncherSyncResponse, error) {
		return controllerwire.LauncherSyncResponse{Prepared: []controllerwire.LauncherPreparation{{LeaseRef: fence}}}, nil
	}}
	control, err := NewControllerControl(wire, controllerwire.ClaimRequest{RunnerVersion: "dev", Kinds: []capability.UnitKind{capability.UnitPlan}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = control.Prepare(t.Context(), []capability.LeaseRef{fence}); err == nil {
		t.Fatal("preparation accepted a fence without the store's lease deadline")
	}
}

type preparationControl struct {
	CloudControl
	prepare func(context.Context, []capability.LeaseRef) (time.Time, error)
}

func (c preparationControl) Prepare(ctx context.Context, fences []capability.LeaseRef) (time.Time, error) {
	return c.prepare(ctx, fences)
}

func TestLaunchOneKeepsLeaseDuringBoundaryPreparation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, _, boundary, control := fixture()
		ready := make(chan struct{})
		var renewals atomic.Int64
		var held context.Context
		l.Control = preparationControl{CloudControl: control, prepare: func(ctx context.Context, _ []capability.LeaseRef) (time.Time, error) {
			count := renewals.Add(1)
			if count == 2 {
				held = ctx
			}
			if count == 5 {
				close(ready)
			}
			return time.Now().Add(time.Minute), nil
		}}
		l.Boundary = preparationBoundary{CloudBoundary: boundary, ready: ready}
		launched, err := l.LaunchOne(t.Context())
		if held == nil || held.Err() == nil {
			t.Fatal("preparation keeper survived publication")
		}
		if !launched || err != nil || renewals.Load() < 5 {
			t.Fatalf("blocking boundary lost preparation: launched=%v renewals=%d error=%v", launched, renewals.Load(), err)
		}
	})
}

type preparationBoundary struct {
	CloudBoundary
	ready <-chan struct{}
}

func (b preparationBoundary) Reserve(ctx context.Context, binding CloudJobBinding, name string, placement CloudPlacement) (CloudNodeReservation, error) {
	select {
	case <-ctx.Done():
		return CloudNodeReservation{}, context.Cause(ctx)
	case <-b.ready:
		return b.CloudBoundary.Reserve(ctx, binding, name, placement)
	}
}

func TestPreparationKeeperUsesServerDeadlineAfterResponseLatency(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, _, _, control := fixture()
		expires := time.Now().Add(30 * time.Second)
		first := true
		l.Control = preparationControl{CloudControl: control, prepare: func(context.Context, []capability.LeaseRef) (time.Time, error) {
			if first {
				first = false
				time.Sleep(20 * time.Second)
				return expires, nil
			}
			return time.Time{}, errors.New("controller unreachable")
		}}
		ctx, stop, _, err := l.keepPreparation(t.Context(), capability.LeaseRef{Kind: capability.UnitNode, ID: "run/job", Holder: "launcher", Generation: 1})
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if ctx.Err() == nil {
			t.Fatal("preparation survived the store's deadline after a delayed response")
		}
	})
}

func TestPreparationKeeperRejectsAlreadyExpiredResponse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, _, _, control := fixture()
		expires := time.Now().Add(10 * time.Second)
		l.Control = preparationControl{CloudControl: control, prepare: func(context.Context, []capability.LeaseRef) (time.Time, error) {
			time.Sleep(20 * time.Second)
			return expires, nil
		}}
		_, stop, _, err := l.keepPreparation(t.Context(), capability.LeaseRef{Kind: capability.UnitNode, ID: "run/job", Holder: "launcher", Generation: 1})
		if stop != nil {
			stop()
		}
		if err == nil {
			t.Fatal("an expired preparation response started the boundary")
		}
	})
}

func TestPreparationRenewalIgnoresPersistentRetirementFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		boundary, kube := boundaryFixture()
		l, _, _, control := fixture()
		var retirementCalls, renewals int
		kube.PrependReactor("list", "nodes", func(action ktesting.Action) (bool, runtime.Object, error) {
			if action.(ktesting.ListAction).GetListRestrictions().Labels.String() == "" {
				return false, nil, nil
			}
			retirementCalls++
			return true, nil, &apierr.Error{Code: hosterr.Forbidden, Message: "retirement denied"}
		})
		preparer := preparationControl{CloudControl: control, prepare: func(context.Context, []capability.LeaseRef) (time.Time, error) {
			renewals++
			return time.Now().Add(limits.DefaultLease), nil
		}}
		l.Kube, l.Boundary, l.Control = kube, boundary, preparer
		ctx, stop, _, err := l.keepPreparation(t.Context(), control.award.Binding.LeaseRef())
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		time.Sleep(4 * limits.Renew(limits.DefaultLease))
		synctest.Wait()
		if ctx.Err() != nil || renewals < 4 {
			t.Fatalf("preparation failed: renewals=%d cause=%v", renewals, context.Cause(ctx))
		}
		if retirementCalls != 0 {
			t.Fatalf("preparation queried retirement %d times", retirementCalls)
		}
		listed := false
		for _, action := range kube.Actions() {
			listed = listed || action.GetVerb() == "list" && action.GetResource().Resource == "jobs"
		}
		if !listed {
			t.Fatal("preparation did not reconcile existing Jobs")
		}
	})
}

func TestPreparationKeepsItsLeaseWhileReconciliationIsSlow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		boundary, kube := boundaryFixture()
		l, _, _, control := fixture()
		kube.PrependReactor("list", "jobs", func(ktesting.Action) (bool, runtime.Object, error) {
			time.Sleep(50 * time.Second)
			return false, nil, nil
		})
		renewals := 0
		l.Kube, l.Boundary, l.Control = kube, boundary, preparationControl{CloudControl: control, prepare: func(ctx context.Context, _ []capability.LeaseRef) (time.Time, error) {
			if err := ctx.Err(); err != nil {
				return time.Time{}, err
			}
			renewals++
			return time.Now().Add(limits.DefaultLease), nil
		}}
		ctx, stop, _, err := l.keepPreparation(t.Context(), control.award.Binding.LeaseRef())
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		time.Sleep(4 * limits.Renew(limits.DefaultLease))
		synctest.Wait()
		if ctx.Err() != nil || renewals < 3 {
			t.Fatalf("a 50s Job list ended preparation: renewals=%d cause=%v", renewals, context.Cause(ctx))
		}
	})
}
