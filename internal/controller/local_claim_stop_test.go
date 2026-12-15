//go:build unix

package controller

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	wingdclient "github.com/sparkwing-dev/sparkwing/internal/wingd/client"
)

func TestHeldLocalClaimIsRetriedOnlyWhenTheControllerStops(t *testing.T) {
	for _, tc := range []struct {
		name            string
		controllerStops bool
	}{
		{"the controller stops", true},
		{"the runner leaves", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wake := waitingWake{waiting: make(chan struct{}, 1)}
			f := newClaimHoldFixture(t, func(s *store.Store) ClaimWake { wake.ClaimWake = s; return wake })
			// safety: Unix socket paths are short, and the test TMPDIR may not be.
			dir, err := os.MkdirTemp("", "swclaim")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			path := filepath.Join(dir, "api.sock")
			listener, err := wingd.ListenSocket(path)
			if err != nil {
				t.Fatal(err)
			}
			serving, stop := context.WithCancel(t.Context())
			defer stop()
			api, answered := f.e.Server.HTTP().API, make(chan struct{}, 1)
			observed := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { api.ServeHTTP(w, r); answered <- struct{}{} })
			served := make(chan error, 1)
			go func() { served <- wingd.ServeAPI(serving, listener, localhostwire.LocalHTTP{API: observed}) }()
			transport := wingdclient.NewAPIClient(path)
			defer transport.CloseIdleConnections()
			runner, err := client.NewEngineClient(client.EngineOptions{URL: wingdclient.APIBaseURL, HTTP: transport, Bearer: func(context.Context) (string, error) { return f.raw, nil }})
			if err != nil {
				t.Fatal(err)
			}
			before := claimUnavailableCount(t)
			ctx, leave := context.WithCancel(t.Context())
			defer leave()
			claimed := make(chan error, 1)
			go func() {
				response, err := runner.Claim(ctx, controllerwire.ClaimRequest{RunnerVersion: "v1", Kinds: []capability.UnitKind{capability.UnitNode}, Wait: controllerwire.MaxClaimWait})
				if err == nil {
					err = errors.New("the held claim answered")
					if response.Claim != nil {
						err = errors.New("an empty queue awarded work")
					}
				}
				claimed <- err
			}()
			select {
			case <-wake.waiting:
			case err := <-claimed:
				t.Fatalf("the claim answered before the controller held it: %v", err)
			}
			if tc.controllerStops {
				stop()
			} else {
				leave()
			}
			err = <-claimed
			// safety: a client returns as soon as it cancels; stop only after the controller has seen it leave.
			<-answered
			stop()
			if err := <-served; err != nil {
				t.Fatal(err)
			}
			counted := claimUnavailableCount(t) - before
			if client.RetryableClaimError(err) != tc.controllerStops {
				t.Errorf("runner error %v: retryable=%v, want %v", err, client.RetryableClaimError(err), tc.controllerStops)
			}
			if left := errors.Is(err, context.Canceled); left == tc.controllerStops {
				t.Errorf("runner error %v: own cancellation=%v, want %v", err, left, !tc.controllerStops)
			}
			if want := map[bool]float64{true: 1, false: 0}[tc.controllerStops]; counted != want {
				t.Errorf("claim_unavailable_total rose by %v, want %v", counted, want)
			}
		})
	}
}

func claimUnavailableCount(t *testing.T) float64 {
	t.Helper()
	registry := prometheus.NewRegistry()
	registry.MustRegister(claimUnavailableTotal)
	families, err := registry.Gather()
	if err != nil || len(families) != 1 || len(families[0].GetMetric()) != 1 {
		t.Fatalf("gather claim unavailable counter: %v %v", families, err)
	}
	return families[0].GetMetric()[0].GetCounter().GetValue()
}
