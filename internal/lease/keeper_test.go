package lease

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func FuzzKeeperCancellationReason(f *testing.F) {
	f.Add("operator requested stop")
	f.Add("")
	f.Add("cancelled by a newer run\nwith unicode: 雪")
	f.Fuzz(func(t *testing.T, reason string) {
		synctest.Test(t, func(t *testing.T) {
			keeper := Keeper{Interval: 10 * time.Second, Lease: time.Minute, Renew: func(context.Context) (Beat, error) {
				return Beat{CancelRequested: true, CancelReason: reason}, nil
			}}
			ctx, stop := keeper.Run(t.Context())
			defer stop()
			<-ctx.Done()
			var cancelled *CancelError
			want := reason
			if want == "" {
				want = "cancel_requested"
			}
			if !errors.As(context.Cause(ctx), &cancelled) || cancelled.Reason != want {
				t.Fatalf("cancellation reason changed: %v", context.Cause(ctx))
			}
		})
	})
}

func TestKeeperHonorsTheReturnedBoundAcrossSlowAndLostRenewals(t *testing.T) {
	for _, responseDelay := range []time.Duration{0, 5 * time.Second, 25 * time.Second} {
		t.Run(responseDelay.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				bound := start.Add(20 * time.Second)
				calls, observed := 0, 0
				keeper := Keeper{
					Interval: time.Minute, Lease: time.Hour,
					Renew: func(ctx context.Context) (Beat, error) {
						calls++
						if calls == 1 {
							time.Sleep(responseDelay)
							return Beat{ExpiresAt: bound}, nil
						}
						<-ctx.Done()
						return Beat{}, context.Cause(ctx)
					},
					Observe: func(Beat) { observed++ },
				}
				ctx, stop := keeper.Run(t.Context())
				<-ctx.Done()
				got := time.Since(start)
				// safety: stop joins the renewal goroutine, which still writes calls and observed.
				stop()
				if got != max(20*time.Second, responseDelay) {
					t.Fatalf("keeper stopped after %v, past its returned bound", got)
				}
				if responseDelay > 20*time.Second && observed != 0 {
					t.Fatalf("expired renewal delivered %d successful observations", observed)
				}
				if responseDelay < 20*time.Second && calls != 2 {
					t.Fatalf("keeper made %d renewals; want a renewal within the funded slice", calls)
				}
				if !errors.Is(context.Cause(ctx), ErrSilent) {
					t.Fatalf("cause=%v", context.Cause(ctx))
				}
			})
		})
	}
}

func TestKeeperStopsOtherExecutionWithoutDelayingSDKCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bound := time.Now().Add(20 * time.Second)
		stopping, release := make(chan struct{}), make(chan struct{})
		calls := 0
		keeper := Keeper{
			Lease: time.Minute, Interval: time.Second,
			Renew: func(context.Context) (Beat, error) {
				return Beat{ExpiresAt: bound, CancelRequested: true}, nil
			},
			ExecutionEnded: func() { calls++; close(stopping); <-release },
		}
		ctx, stop := keeper.Run(t.Context())
		<-ctx.Done()
		synctest.Wait()
		if calls != 0 {
			t.Fatal("requested cancellation stopped execution before its cleanup bound")
		}
		execution := ExecutionContext(ctx)
		<-execution.Done()
		<-stopping
		if !time.Now().Equal(bound) {
			t.Fatalf("execution stopped at %v, want %v", time.Now(), bound)
		}
		close(release)
		stop()
		if calls != 1 {
			t.Fatalf("execution stopped %d times", calls)
		}
	})
}

func TestKeeperLeaseStartsWhenRenewalIsSent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		calls := 0
		keeper := Keeper{
			Interval: 20 * time.Second, Lease: time.Minute,
			Renew: func(ctx context.Context) (Beat, error) {
				calls++
				if calls == 2 {
					time.Sleep(15 * time.Second)
				}
				if calls <= 2 {
					return Beat{}, nil
				}
				<-ctx.Done()
				return Beat{}, context.Cause(ctx)
			},
		}
		ctx, stop := keeper.Run(t.Context())
		defer stop()
		<-ctx.Done()
		if got := time.Since(start); got != 80*time.Second {
			t.Fatalf("lease lasted %v; want 80s including renewal round trip", got)
		}
		if !errors.Is(context.Cause(ctx), ErrSilent) {
			t.Fatalf("cause=%v", context.Cause(ctx))
		}
	})
}

func TestKeeperRetriesAHungRenewalBeforeTheLeaseRunsOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		keeper := Keeper{
			Interval: time.Minute, Lease: 3 * time.Minute, Attempt: 45 * time.Second,
			Renew: func(ctx context.Context) (Beat, error) {
				calls++
				if calls%2 == 0 {
					<-ctx.Done()
					return Beat{}, context.Cause(ctx)
				}
				time.Sleep(30 * time.Second)
				return Beat{}, nil
			},
		}
		ctx, stop := keeper.Run(t.Context())
		defer stop()
		time.Sleep(time.Hour)
		if err := context.Cause(ctx); err != nil {
			t.Fatalf("a controller that answers every other renewal in 30s lost the lease after %d renewals: %v", calls, err)
		}
	})
}

func TestKeeperRetriesAFailedRenewalWithJitteredBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls []time.Time
		unavailable := &apierr.Error{Code: hosterr.Unavailable, Message: "controller busy"}
		keeper := Keeper{
			Interval: time.Minute, Lease: 3 * time.Minute, Attempt: 45 * time.Second,
			Renew: func(context.Context) (Beat, error) {
				calls = append(calls, time.Now())
				if len(calls)%4 != 1 {
					return Beat{}, unavailable
				}
				return Beat{}, nil
			},
		}
		ctx, stop := keeper.Run(t.Context())
		time.Sleep(time.Hour)
		err := context.Cause(ctx)
		stop()
		if err != nil {
			t.Fatalf("three failed renewals in a row lost the lease after %d renewals: %v", len(calls), err)
		}
		for i := 1; i < len(calls); i++ {
			if i%4 == 1 {
				continue
			}
			ceiling := time.Second << ((i - 2) % 4)
			if gap := calls[i].Sub(calls[i-1]); gap < ceiling/2 || gap > ceiling {
				t.Fatalf("retry %d came %v after the failure, want between %v and %v", i, gap, ceiling/2, ceiling)
			}
		}
	})
}

func TestKeeperWithoutAnAttemptBoundWaitsForASlowRenewal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		keeper := Keeper{
			Interval: time.Minute, Lease: 3 * time.Minute,
			Renew: func(context.Context) (Beat, error) {
				calls++
				time.Sleep(50 * time.Second)
				return Beat{}, nil
			},
		}
		ctx, stop := keeper.Run(t.Context())
		time.Sleep(time.Hour)
		err := context.Cause(ctx)
		stop()
		if err != nil || calls < 20 {
			t.Fatalf("renewals that each take 50s lost the lease after %d renewals: %v", calls, err)
		}
	})
}

func TestKeeperObservesCancellationOnTheNextFundedBeat(t *testing.T) {
	for _, bound := range []time.Duration{time.Minute, 2 * time.Minute, 3 * time.Minute} {
		t.Run(bound.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				keeper := Keeper{
					Lease: 3 * time.Minute, Interval: time.Minute,
					WaitCancellation: func(context.Context) *CancelError { return nil },
					Renew: func(context.Context) (Beat, error) {
						now := time.Now()
						return Beat{ExpiresAt: now.Add(bound), CancelRequested: now.After(start)}, nil
					},
				}
				ctx, stop := keeper.Run(t.Context())
				defer stop()
				<-ctx.Done()
				elapsed := time.Since(start)
				if elapsed != bound/3 {
					t.Fatalf("observed cancellation after %v, want %v", elapsed, bound/3)
				}
				t.Logf("renewal observed cancellation after %v with the watch unavailable", elapsed)
				if _, ok := errors.AsType[*CancelError](context.Cause(ctx)); !ok {
					t.Fatalf("renewal did not deliver cancellation: %v", context.Cause(ctx))
				}
			})
		})
	}
}

func TestKeeperStopsAtFundedExpiryWithTheControllerUnreachable(t *testing.T) {
	for _, bound := range []time.Duration{time.Minute, 3 * time.Minute} {
		t.Run(bound.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				keeper := Keeper{
					Lease: 3 * time.Minute, Interval: time.Minute, Attempt: 45 * time.Second,
					WaitCancellation: func(context.Context) *CancelError { return nil },
					Renew: func(context.Context) (Beat, error) {
						if time.Now().Equal(start) {
							return Beat{ExpiresAt: start.Add(bound)}, nil
						}
						return Beat{}, errors.New("controller unreachable")
					},
				}
				ctx, stop := keeper.Run(t.Context())
				defer stop()
				<-ctx.Done()
				elapsed := time.Since(start)
				if elapsed != bound || !errors.Is(context.Cause(ctx), ErrSilent) {
					t.Fatalf("keeper stopped after %v with %v; want %v and lease silence", elapsed, context.Cause(ctx), bound)
				}
				t.Logf("keeper stopped execution %v after the last successful beat", elapsed)
			})
		})
	}
}
