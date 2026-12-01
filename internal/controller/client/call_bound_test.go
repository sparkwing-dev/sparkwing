package client

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error { l.once.Do(func() { close(l.closed) }); return nil }
func (*pipeListener) Addr() net.Addr { return &net.TCPAddr{} }

// safety: runner is shaped like the local runner's socket client, with RequestTimeout's fixed 45 s total and header
// timeouts; calls is its call client, which has neither.
func pipeController(t *testing.T, handler http.Handler) (runner, calls *http.Client) {
	t.Helper()
	listener := &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
	server := &http.Server{Handler: handler}
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(listener) }()
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		client, server := net.Pipe()
		select {
		case listener.conns <- server:
			return client, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	fixed := &http.Transport{ResponseHeaderTimeout: 45 * time.Second, DialContext: dial}
	open := &http.Transport{DialContext: dial}
	t.Cleanup(func() {
		fixed.CloseIdleConnections()
		open.CloseIdleConnections()
		_ = server.Close()
		<-done
	})
	return &http.Client{Timeout: 45 * time.Second, Transport: fixed}, &http.Client{Transport: open}
}

func boundedController(t *testing.T, runner, calls *http.Client) *engineClient {
	t.Helper()
	c, err := newEngineClient(EngineOptions{URL: "http://controller", HTTP: runner, Calls: calls, CallBound: limits.DefaultLease})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func renewalAnswer(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(controllerwire.RenewalResponse{ExpiresAt: time.Now().Add(limits.DefaultLease).UTC(), WatchedJobs: []string{}})
}

func TestBoundedCallWaitsForAControllerSlowerThanTheRunnerTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runner, calls := pipeController(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			time.Sleep(60 * time.Second)
			renewalAnswer(w)
		}))
		unbounded, err := newEngineClient(EngineOptions{URL: "http://controller", HTTP: runner})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := unbounded.Renew(t.Context(), "claim", controllerwire.RenewalRequest{}); err == nil {
			t.Fatal("the runner's fixed timeout waited 60 s; the test no longer shows the abandoned call")
		}
		started := time.Now()
		if _, err := boundedController(t, runner, calls).Renew(t.Context(), "claim", controllerwire.RenewalRequest{}); err != nil {
			t.Fatalf("a bounded call abandoned a controller that answered after %s: %v", time.Since(started), err)
		}
	})
}

func TestBoundedCallThatIsNeverAnsweredEndsAtItsBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runner, calls := pipeController(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
		}))
		started := time.Now()
		_, err := boundedController(t, runner, calls).ReconcileJob(t.Context(), "run", "job", controllerwire.ReconcileRequest{Policy: "none"})
		if elapsed := time.Since(started); err == nil || elapsed != limits.DefaultLease {
			t.Fatalf("an unanswered reconcile ended after %s with %v, want an error at one lease length (%s)", elapsed, err, limits.DefaultLease)
		}
	})
}

func TestBoundedCallEndsAtItsBoundAcrossRetries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var attempts atomic.Int32
		runner, calls := pipeController(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			attempts.Add(1)
			select {
			case <-time.After(50 * time.Second):
			case <-r.Context().Done():
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"code":"unavailable","message":"request failed","details":{"retry_after_ms":1000}}}`))
		}))
		started := time.Now()
		_, err := boundedController(t, runner, calls).Renew(t.Context(), "claim", controllerwire.RenewalRequest{})
		if elapsed := time.Since(started); err == nil || elapsed != limits.DefaultLease || attempts.Load() != 4 {
			t.Fatalf("a retried heartbeat ended after %s and %d attempts with %v, want an error at one lease length (%s) across all four attempts", elapsed, attempts.Load(), err, limits.DefaultLease)
		}
	})
}

func TestBoundedReplyThatStallsAfterItsHeadersEndsAtItsBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runner, calls := pipeController(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"expires_at":`))
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}))
		started := time.Now()
		_, err := boundedController(t, runner, calls).Renew(t.Context(), "claim", controllerwire.RenewalRequest{})
		if elapsed := time.Since(started); err == nil || elapsed != limits.DefaultLease {
			t.Fatalf("a reply stalled after its headers ended after %s with %v, want an error at one lease length", elapsed, err)
		}
	})
}

func TestStalledLocalHostRequestsEndWhileTheAwardIsLive(t *testing.T) {
	for name, request := range map[string]func(context.Context, *LocalHostClient) error{
		"snapshot": func(ctx context.Context, c *LocalHostClient) error {
			_, err := c.ReadSnapshot(ctx, "run")
			return err
		},
		"node state": func(ctx context.Context, c *LocalHostClient) error {
			_, err := c.ReadNode(ctx, runspec.NodeRef{RunID: "run", NodeID: "job"})
			return err
		},
		"finish": func(ctx context.Context, c *LocalHostClient) error {
			_, err := c.FinishRunAndUnit(ctx, runstate.FinishRunRequest{
				Transition: runstate.RunCompletion{RunID: "run", Cause: runstate.RunFinish},
			})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const bound = 5 * time.Second
				ctx, cancel := context.WithTimeout(t.Context(), 3*bound)
				defer cancel()
				attempts := 0
				c := boundedLocalHost(t, bound, func(r *http.Request) (*http.Response, error) {
					attempts++
					<-r.Context().Done()
					return nil, r.Context().Err()
				})
				started := time.Now()
				err := request(ctx, c)
				if elapsed := time.Since(started); elapsed != bound || attempts != 1 || ctx.Err() != nil || !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("after %s and %d attempts: error=%v, award context=%v; want a deadline at %s with the award live", elapsed, attempts, err, ctx.Err(), bound)
				}
			})
		})
	}
}

func TestLocalHostSnapshotRetriesWithinTheOriginalDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const bound = 5 * time.Second
		reply, err := json.Marshal(runstate.RunSnapshot{Run: runstate.RunRow{Execution: runstate.Execution{ID: "run"}}})
		if err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		attempts := 0
		c := boundedLocalHost(t, bound, func(r *http.Request) (*http.Response, error) {
			attempts++
			deadline, _ := r.Context().Deadline()
			if !deadline.Equal(started.Add(bound)) {
				t.Errorf("attempt %d has deadline %v, want %v", attempts, deadline, started.Add(bound))
			}
			if attempts == 1 {
				return engineResponse(http.StatusServiceUnavailable, `{"error":{"code":"unavailable","message":"controller restarting"}}`), nil
			}
			return engineResponse(http.StatusOK, string(reply)), nil
		})
		snapshot, err := c.ReadSnapshot(t.Context(), "run")
		if err != nil || snapshot.Run.ID != "run" || attempts != 2 {
			t.Fatalf("read after %d attempts returned run %q and error %v", attempts, snapshot.Run.ID, err)
		}
	})
}

func TestRetriedPlanSubmissionEndsAtTheControllersCallBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const bound = 5 * time.Second
		attempts := 0
		controller, err := NewEngineClient(EngineOptions{
			URL: "http://controller", CallBound: bound,
			Calls: &http.Client{Transport: engineTransport(func(r *http.Request) (*http.Response, error) {
				attempts++
				return engineResponse(http.StatusServiceUnavailable, `{"error":{"code":"unavailable","message":"controller restarting"}}`), nil
			})},
		})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 3*bound)
		defer cancel()
		started := time.Now()
		err = RetryHeldRequest(ctx, controller, func(ctx context.Context) error {
			_, err := controller.AcceptPlan(ctx, "run", controllerwire.PlanSubmission{})
			return err
		})
		if elapsed := time.Since(started); elapsed != bound || attempts < 2 || ctx.Err() != nil || !errors.Is(err, errCallDeadline) {
			t.Fatalf("submission ended after %s and %d attempts with %v, want the call deadline at %s", elapsed, attempts, err, bound)
		}
	})
}

func boundedLocalHost(t *testing.T, bound time.Duration, transport engineTransport) *LocalHostClient {
	t.Helper()
	c, err := NewLocalHostClient(EngineOptions{
		URL: "http://controller", Calls: &http.Client{Transport: transport}, CallBound: bound,
		Bearer: func(context.Context) (string, error) { return "owner-award", nil },
	}, "run")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestHeldSnapshotReadsKeepTheirWaitAboveTheCallBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const held = localhostwire.MaxSnapshotWait
		runner, calls := pipeController(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(limits.DefaultLease + held - time.Second):
				w.WriteHeader(http.StatusNotModified)
			case <-r.Context().Done():
			}
		}))
		c := boundedController(t, runner, calls)
		read := func(wait *heldRead) error {
			return c.send(t.Context(), "GET", "/api/v1/runs/{run}/local-host/snapshot", "/api/v1/runs/run/local-host/snapshot", "", nil, nil, wait)
		}
		if err := read(&heldRead{after: "1", wait: held}); err != nil {
			t.Fatalf("a held snapshot read lost its wait allowance: %v", err)
		}
		if err := read(nil); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("an unheld read past one lease length ended with %v, want its bound", err)
		}
	})
}

func TestCallClientCarriesOnlyControllerCalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var transfers, calls atomic.Int32
		transfer := engineTransport(func(r *http.Request) (*http.Response, error) {
			if deadline, ok := r.Context().Deadline(); !ok || time.Until(deadline) != 45*time.Second {
				t.Errorf("a log upload's deadline is %v, %v; want the runner's 45 s", deadline, ok)
			}
			transfers.Add(1)
			return engineResponse(http.StatusCreated, ""), nil
		})
		call := engineTransport(func(*http.Request) (*http.Response, error) {
			calls.Add(1)
			return engineResponse(http.StatusOK, `{"expires_at":"2026-01-01T00:00:00Z","cancel_requested":false,"watched":false,"watched_jobs":[]}`), nil
		})
		c := boundedController(t, &http.Client{Timeout: 45 * time.Second, Transport: transfer}, &http.Client{Transport: call})
		uploader := &nativeLogUploader{transport: c}
		if err := uploader.put(t.Context(), 1, blob.LogUploadURL{URL: "https://storage.example/object", ExpiresAt: time.Now().Add(time.Minute)}, []byte("hello")); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Renew(t.Context(), "claim", controllerwire.RenewalRequest{}); err != nil {
			t.Fatal(err)
		}
		if transfers.Load() != 1 || calls.Load() != 1 {
			t.Fatalf("%d transfers and %d calls reached the transfer and call clients, want one each", transfers.Load(), calls.Load())
		}
	})
}

func TestCallClientRequiresItsBound(t *testing.T) {
	for name, options := range map[string]EngineOptions{
		"client without bound": {URL: "http://controller", Calls: &http.Client{}},
		"bound without client": {URL: "http://controller", CallBound: time.Minute},
	} {
		if _, err := newEngineClient(options); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
