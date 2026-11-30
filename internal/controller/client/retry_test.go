package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"syscall"
	"testing"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func TestRetryableTransportError(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"missing_socket", &net.OpError{Op: "dial", Net: "unix", Err: os.ErrNotExist}, true},
		{"missing_pipe", &os.PathError{Op: "connect", Path: "controller", Err: os.ErrNotExist}, true},
		{"lost_reply", io.ErrUnexpectedEOF, true},
		{"missing_file", os.ErrNotExist, false},
		{"socket_permission", &net.OpError{Op: "dial", Net: "unix", Err: os.ErrPermission}, false},
		{"pipe_permission", &os.PathError{Op: "connect", Path: "controller", Err: os.ErrPermission}, false},
		{"authentication", &apierr.Error{Code: hosterr.Unauthenticated}, false},
		{"policy", &apierr.Error{Code: hosterr.Forbidden}, false},
		{"cancelled", context.Canceled, false},
		{"protocol", errors.New("invalid response"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := RetryableTransportError(fmt.Errorf("controller request: %w", tc.err)); got != tc.want {
				t.Fatalf("retryable = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMissingSocketDoesNotReplayClaim(t *testing.T) {
	calls := 0
	c := testEngine(t, func(*http.Request) (*http.Response, error) {
		calls++
		return nil, &net.OpError{Op: "dial", Net: "unix", Err: os.ErrNotExist}
	})
	_, err := c.Claim(t.Context(), controllerwire.ClaimRequest{Kinds: []capability.UnitKind{capability.UnitNode}})
	if !RetryableTransportError(err) || calls != 1 {
		t.Fatalf("claim calls = %d, error = %v", calls, err)
	}
}

func TestClaimConnectionFailuresDoNotBroadenTransportRetries(t *testing.T) {
	failure := &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ENETUNREACH}
	if !RetryableClaimError(failure) || RetryableTransportError(failure) {
		t.Fatalf("claim retry=%v transport retry=%v", RetryableClaimError(failure), RetryableTransportError(failure))
	}
}

func TestParseRetryAfterClampsBeforeConverting(t *testing.T) {
	for _, raw := range []string{"9223372036", "92233720368547758", "99999999999999999999999"} {
		resp := &http.Response{Header: http.Header{"Retry-After": []string{raw}}}
		got, ok := parseRetryAfter(resp)
		if !ok || got != maxRetryAfter {
			t.Errorf("Retry-After %s = %s ok=%v, want %s", raw, got, ok, maxRetryAfter)
		}
	}
	resp := &http.Response{Header: http.Header{"Retry-After": []string{"7"}}}
	if got, ok := parseRetryAfter(resp); !ok || got != 7*time.Second {
		t.Errorf("Retry-After 7 = %s ok=%v, want 7s", got, ok)
	}
}

func TestOwnerJobRequestsRecoverFromUnixDialRefusal(t *testing.T) {
	for _, operation := range []struct {
		name  string
		reply any
		call  func(context.Context, *engineClient) error
	}{
		{"transition", runstate.Applied{}, func(ctx context.Context, engine *engineClient) error {
			host := &LocalHostClient{transport: engine, run: "r1"}
			_, err := host.TransitionNode(ctx, runspec.NodeRef{RunID: "r1", NodeID: "j1"}, runstate.Actor{Kind: runstate.ActorRunHost}, runstate.NodeCommandPayload{})
			return err
		}},
		{"reconcile", controllerwire.ReconcileResponse{Kind: "dispatch", Job: controllerwire.ExecutionJob{JobDetail: controllerwire.JobDetail{ID: "j1"}}}, func(ctx context.Context, engine *engineClient) error {
			_, err := engine.ReconcileJob(ctx, "r1", "j1", controllerwire.ReconcileRequest{MaterializeOnly: true})
			return err
		}},
	} {
		t.Run(operation.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			reply, err := json.Marshal(operation.reply)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			engine := testEngine(t, func(req *http.Request) (*http.Response, error) {
				calls++
				body, err := io.ReadAll(req.Body)
				if err != nil || len(body) == 0 {
					t.Fatalf("attempt %d lost the request body: %s, %v", calls, body, err)
				}
				if calls <= 4 {
					return nil, &net.OpError{Op: "dial", Net: "unix", Err: syscall.ECONNREFUSED}
				}
				return engineResponse(http.StatusOK, string(reply)), nil
			})
			if err := operation.call(ctx, engine); err != nil {
				t.Fatalf("owner request abandoned after %d attempts: %v", calls, err)
			}
			if calls != 5 {
				t.Fatalf("attempts = %d, want 5", calls)
			}
		})
	}
}
