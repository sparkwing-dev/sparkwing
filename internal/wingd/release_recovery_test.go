package wingd_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	"github.com/sparkwing-dev/sparkwing/internal/wingd/client"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

// The holder PID in these tests is the test process, which outlives every outage as a runner does,
// so holder liveness cannot return the capacity.
func TestReleaseLostToAControllerOutageReturnsCapacityOnceItAnswers(t *testing.T) {
	for _, test := range []struct {
		name   string
		bound  time.Duration
		cancel bool
	}{{"finished job", 5 * time.Second, false}, {"cancelled wait", time.Second, true}} {
		t.Run(test.name, func(t *testing.T) {
			home := shortHome(t)
			state, err := teststore.Open(t, filepath.Join(home, "state.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = state.Close() })
			start := func() *testDaemon {
				return startDaemon(t, wingd.Config{Home: home, Sampler: newFakeSampler(2, 8<<30), AdmissionStore: state})
			}
			daemon := start()
			cores := func(run string) wingwire.AdmissionRequest {
				return wingwire.AdmissionRequest{RunID: wingwire.HolderRef(run), Resources: wingwire.HostResources{Cores: 2}, CostSource: wingwire.CostSourcePin}
			}
			// safety: the recorder is read only while its writers wait out the outage.
			var logged []string
			connect := func(t *testing.T) *client.Client {
				cl, err := client.EnsureDaemon(t.Context(), client.Options{Home: home, Version: "v1.0.0", Spawn: errSpawn, Logf: func(format string, args ...any) {
					logged = append(logged, fmt.Sprintf(format, args...))
				}})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = cl.Close() })
				return cl
			}
			held, err := connect(t).Acquire(t.Context(), cores("held"), nil)
			if err != nil {
				t.Fatal(err)
			}
			observer := ensure(t, home, "")
			// safety: socket reads never let a bubble's clock advance, so controllers run outside it.
			controller := make(chan func())
			ran := make(chan struct{})
			go func() {
				for step := range controller {
					step()
					ran <- struct{}{}
				}
			}()
			defer close(controller)
			outside := func(step func()) { controller <- step; <-ran }

			synctest.Test(t, func(t *testing.T) {
				release := held.Release
				if test.cancel {
					waiting := connect(t)
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					queued, done := make(chan struct{}, 1), make(chan error, 1)
					go func() {
						_, err := waiting.Acquire(ctx, cores("waiting"), func(wingwire.Queued) {
							select {
							case queued <- struct{}{}:
							default:
							}
						})
						done <- err
					}()
					<-queued
					release = func() error { cancel(); return <-done }
				}
				outside(func() { daemon.stopAndWait(t) })
				began := time.Now()
				if err := release(); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("release during the outage = %v, want deadline exceeded", err)
				}
				if waited := time.Since(began); waited > test.bound+time.Second {
					t.Fatalf("release delayed its caller by %s, want about %s", waited, test.bound)
				}
				time.Sleep(time.Hour)
				synctest.Wait()
				if len(logged) != 1 || !strings.Contains(logged[0], "retrying until the controller answers") {
					t.Errorf("pending release logged %q, want one retry notice", logged)
				}
				outside(func() { daemon = start() })
				time.Sleep(5 * time.Second)
				queue, err := observer.QueueState(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if test.cancel {
					if len(queue.Waiters) != 0 {
						t.Fatalf("the cancelled wait is still queued 5s after the controller returned: %+v", queue.Waiters)
					}
					return
				}
				if len(queue.Holders) != 0 {
					t.Fatalf("the finished job still holds %v cores 5s after the controller returned", queue.Holders[0].Resources.Cores)
				}
			})
		})
	}
}

func TestRepeatedReleaseNeverFreesTheParticipantsNewerLease(t *testing.T) {
	home := shortHome(t)
	startDaemon(t, wingd.Config{Home: home, Sampler: newFakeSampler(2, 8<<30)})
	request := wingwire.AdmissionRequest{RunID: wingwire.HolderRef("job"), Resources: wingwire.HostResources{Cores: 2}, CostSource: wingwire.CostSourcePin}
	older, err := ensure(t, home, "").Acquire(t.Context(), request, nil)
	if err != nil {
		t.Fatal(err)
	}
	duplicate, err := ensure(t, home, "").Reattach(t.Context(), older.Token, "job")
	if err != nil {
		t.Fatal(err)
	}
	if err := older.Release(); err != nil {
		t.Fatal(err)
	}
	newer, err := ensure(t, home, "").Acquire(t.Context(), request, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := duplicate.Release(); err != nil {
		t.Fatalf("repeated release of the older lease: %v", err)
	}
	if !newer.HeldAt(t.Context(), ^uint64(0)) {
		t.Fatal("a repeated release freed the participant's newer lease")
	}
	if err := newer.Release(); err != nil {
		t.Fatal(err)
	}
}
