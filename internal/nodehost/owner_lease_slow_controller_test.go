package nodehost

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/lease"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type unusedPrivateState struct{ PrivateHostState }

func TestOwnerKeepsItsLeaseWhileTheControllerAnswersHeartbeatsSlowly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// safety: the fake controller loses each heartbeat after an answered one, answers the next in 40s, and never
		// answers other requests, so the keeper must retry a lost renewal within its lease.
		var mu sync.Mutex
		answerNext := false
		transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			answer := false
			if strings.HasSuffix(r.URL.Path, "/heartbeat") {
				mu.Lock()
				answer, answerNext = answerNext, !answerNext
				mu.Unlock()
			}
			if !answer {
				<-r.Context().Done()
				return nil, r.Context().Err()
			}
			select {
			case <-r.Context().Done():
				mu.Lock()
				answerNext = true
				mu.Unlock()
				return nil, r.Context().Err()
			case <-time.After(40 * time.Second):
			}
			body := `{"expires_at":"` + time.Now().Add(limits.DefaultLease).UTC().Format(time.RFC3339Nano) + `","cancel_requested":false,"watched":false,"watched_jobs":[]}`
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
		})
		controller, err := client.NewEngineClient(client.EngineOptions{
			URL: "http://sparkwing-api", HTTP: &http.Client{Transport: transport, Timeout: 45 * time.Second},
			Bearer: func(context.Context) (string, error) { return "owner-bearer", nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		state, err := NewRemoteHostStore(controller, unusedPrivateState{}, "owner", func() bool { return false })
		if err != nil {
			t.Fatal(err)
		}
		traffic, stopTraffic := context.WithCancel(t.Context())
		var inflight sync.WaitGroup
		for range 32 {
			inflight.Go(func() { _, _ = controller.ReadRun(traffic, "run") })
		}
		cfg, _ := nativeConfigFixture(t)
		services, err := nativeServices(t.Context(), cfg, func(string, string) (net.Listener, error) { return &processListener{closed: make(chan struct{})}, nil })
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := services.Close(); err != nil {
				t.Error(err)
			}
		}()
		keeper := services.Config.Lease
		keeper.Renew = func(ctx context.Context) (lease.Beat, error) {
			beat, err := state.RenewOwner(ctx, runstate.Actor{}, false)
			return lease.Beat{ExpiresAt: beat.ExpiresAt}, err
		}
		owner, stop := keeper.Run(t.Context())
		time.Sleep(time.Hour)
		err = context.Cause(owner)
		stop()
		stopTraffic()
		inflight.Wait()
		if err != nil {
			t.Fatalf("owner lost its lease to a controller that answers after each lost heartbeat in 40s: %v", err)
		}
	})
}
