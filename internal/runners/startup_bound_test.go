package runners

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/internal/nodehost"
	"github.com/sparkwing-dev/sparkwing/internal/store"
)

type startupController struct {
	controllerwire.Controller
	renew func(context.Context) (controllerwire.RenewalResponse, error)
}

func (c startupController) Renew(ctx context.Context, _ string, _ controllerwire.RenewalRequest) (controllerwire.RenewalResponse, error) {
	return c.renew(ctx)
}

type stalledSnapshot struct{ *hostingState }

func (stalledSnapshot) ReadSnapshot(ctx context.Context, _ string) (store.RunSnapshot, error) {
	<-ctx.Done()
	return store.RunSnapshot{}, context.Cause(ctx)
}

// safety: startupHosting is the local runner's hosting shape; each stage either answers at once or stalls until its
// context ends, and bindCtx receives the context the services keep.
func startupHosting(t *testing.T, bound time.Duration, stalled string, bindCtx *context.Context) (Hosting, controllerwire.ClaimedUnit, nodehost.RunInput) {
	t.Helper()
	unit, principal, state := hostingStateFor(t, capability.UnitTrigger)
	input, err := nodehost.NewRunInput(unit)
	if err != nil {
		t.Fatal(err)
	}
	h := Hosting{ControllerURL: "http://controller", CallBound: bound, NewController: func(client.EngineOptions) (controllerwire.Controller, error) {
		return startupController{renew: func(ctx context.Context) (controllerwire.RenewalResponse, error) {
			if stalled == "confirmation" {
				<-ctx.Done()
				return controllerwire.RenewalResponse{}, context.Cause(ctx)
			}
			return controllerwire.RenewalResponse{ExpiresAt: time.Now().Add(limits.DefaultLease)}, nil
		}}, nil
	}, Bind: func(ctx context.Context, _ controllerwire.ClaimedUnit, _ controllerwire.Controller) (nodehost.NativeServices, capability.Principal, error) {
		if bindCtx != nil {
			*bindCtx = ctx
		}
		if stalled == "binding" {
			<-ctx.Done()
			return nodehost.NativeServices{}, principal, context.Cause(ctx)
		}
		services := nodehost.NativeServices{}
		services.Config.Store = state
		if stalled == "snapshot read" {
			services.Config.Store = stalledSnapshot{state}
		}
		return services, principal, nil
	}}
	if bound > 0 {
		h.Calls = &http.Client{}
	}
	return h, unit, input
}

func TestStalledStartupEndsWhenTheAwardsLeaseLapses(t *testing.T) {
	for stage, want := range map[string]time.Duration{
		// safety: hostingAward's lease ends a minute after the claim, and the confirmation renews it for one lease.
		"confirmation":  time.Minute,
		"binding":       limits.DefaultLease,
		"snapshot read": limits.DefaultLease,
	} {
		t.Run(stage, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h, unit, input := startupHosting(t, limits.DefaultLease, stage, nil)
				started := time.Now()
				_, _, err := h.bind(t.Context(), unit, unit, input)
				if elapsed := time.Since(started); !errors.Is(err, errStartupExpired) || elapsed != want {
					t.Fatalf("a stalled %s ended after %s with %v, want the startup to expire after %s", stage, elapsed, err, want)
				}
			})
		})
	}
}

func TestStartedAwardKeepsItsContextPastTheStartupLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var services context.Context
		h, unit, input := startupHosting(t, limits.DefaultLease, "", &services)
		if _, _, err := h.bind(t.Context(), unit, unit, input); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * limits.DefaultLease)
		if err := context.Cause(services); err != nil {
			t.Fatalf("the started award's services lost their context after its startup: %v", err)
		}
	})
}

func TestStartupWithoutACallBoundIsNotEndedAtTheAwardsLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, unit, input := startupHosting(t, 0, "binding", nil)
		ctx, stop := context.WithTimeout(t.Context(), 10*time.Minute)
		defer stop()
		if _, _, err := h.bind(ctx, unit, unit, input); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errStartupExpired) {
			t.Fatalf("a Cloud-shaped startup ended with %v, want only its caller's deadline", err)
		}
	})
}
