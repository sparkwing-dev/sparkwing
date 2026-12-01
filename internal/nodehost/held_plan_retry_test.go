package nodehost

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	controllerclient "github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func TestHeldPlanRecoversAfterControllerTimeoutAndSocketRefusals(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls int
		var expectedBody string
		client, err := controllerclient.NewEngineClient(controllerclient.EngineOptions{
			URL: "http://controller",
			HTTP: &http.Client{Transport: stateRestartTransport(func(request *http.Request) (*http.Response, error) {
				defer request.Body.Close()
				body, err := io.ReadAll(request.Body)
				if err != nil {
					t.Fatal(err)
				}
				calls++
				if calls == 1 {
					expectedBody = string(body)
					return nil, context.DeadlineExceeded
				}
				if string(body) != expectedBody || request.URL.Path != "/api/v1/runs/run/plan" {
					t.Fatalf("plan replay changed path or body: %s %s", request.URL.Path, body)
				}
				if calls < 5 {
					return nil, &net.OpError{Op: "dial", Net: "unix", Err: syscall.ECONNREFUSED}
				}
				reply, err := json.Marshal(controllerwire.PlanAccepted{Replayed: true})
				if err != nil {
					t.Fatal(err)
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(reply)))}, nil
			})},
		})
		if err != nil {
			t.Fatal(err)
		}
		adapter := &RemoteHostStore{controller: client}
		plan, err := adapter.AcceptPlan(t.Context(), store.PlanAcceptance{RunID: "run", Seal: runspec.SealInput{Plan: []byte(`{"jobs":[]}`)}})
		if err != nil || !plan.Replayed || calls != 5 {
			t.Fatalf("plan replay: calls=%d replayed=%t err=%v", calls, plan.Replayed, err)
		}
	})
}

func TestStalledLocalPlanSubmissionEndsWhileTheAwardIsLive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const bound = 5 * time.Second
		ctx, cancel := context.WithTimeout(t.Context(), 3*bound)
		defer cancel()
		calls := 0
		client, err := controllerclient.NewEngineClient(controllerclient.EngineOptions{
			URL: "http://controller", CallBound: bound,
			Calls: &http.Client{Transport: stateRestartTransport(func(request *http.Request) (*http.Response, error) {
				defer request.Body.Close()
				calls++
				<-request.Context().Done()
				return nil, request.Context().Err()
			})},
		})
		if err != nil {
			t.Fatal(err)
		}
		adapter := &RemoteHostStore{controller: client}
		started := time.Now()
		_, err = adapter.AcceptPlan(ctx, store.PlanAcceptance{RunID: "run", Seal: runspec.SealInput{Plan: []byte(`{"jobs":[]}`)}})
		if elapsed := time.Since(started); elapsed != bound || calls != 1 || ctx.Err() != nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("plan submission after %s and %d attempts: error=%v, award context=%v; want a deadline at %s with the award live", elapsed, calls, err, ctx.Err(), bound)
		}
	})
}

type heldPlanAttempt struct {
	controllerwire.Controller
	accept func(context.Context) error
}

func (c heldPlanAttempt) AcceptPlan(ctx context.Context, _ string, _ controllerwire.PlanSubmission) (controllerwire.PlanAccepted, error) {
	return controllerwire.PlanAccepted{}, c.accept(ctx)
}

func TestHeldPlanStopsOnAuthorityRefusalOrAwardCancellation(t *testing.T) {
	for _, test := range []struct {
		name    string
		failure error
		cancel  bool
		want    error
	}{
		{"refusal", &apierr.Error{Code: hosterr.LockHeld}, false, nil},
		{"lease ended", &net.OpError{Op: "dial", Net: "unix", Err: syscall.ECONNREFUSED}, true, context.Canceled},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			adapter := &RemoteHostStore{controller: heldPlanAttempt{accept: func(context.Context) error {
				calls++
				if test.cancel {
					cancel()
				}
				return test.failure
			}}}
			_, err := adapter.AcceptPlan(ctx, store.PlanAcceptance{})
			want := test.want
			if want == nil {
				want = test.failure
			}
			if calls != 1 || !errors.Is(err, want) {
				t.Fatalf("acceptance calls=%d err=%v, want one call and %v", calls, err, want)
			}
		})
	}
}
