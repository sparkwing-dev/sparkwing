//go:build unix

package localcontroller

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/nodehost"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/secrets"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func settlePlan() nodewire.PlanDoc {
	return nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{ID: "leaf", Inline: true, ResultStep: "run", Steps: []nodewire.StepSpec{{ID: "run"}}}}}
}

func (a *localAward) cancelRun(ctx context.Context, t *testing.T) {
	t.Helper()
	run, err := a.binding.Tenant.ReadRun(ctx, a.admitted.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.binding.Tenant.TransitionRun(ctx, runstate.RunTransition{RunID: runspec.RunID(a.admitted.RunID), Actor: runstate.Actor{Kind: runstate.ActorOperator, Authority: run.Request.AuthorityRef}, To: runstate.RunCancelled, Cause: runstate.RunCancel}); err != nil {
		t.Fatal(err)
	}
}

func (a *localAward) requireCancelled(t *testing.T, completion error, outcome string) {
	t.Helper()
	if completion != nil || outcome != string(runstate.RunCancelled) {
		t.Fatalf("run ended %q: %v; want cancelled", outcome, completion)
	}
	a.requireSettled(t)
}

func (a *localAward) requireSettled(t *testing.T) {
	t.Helper()
	stored, err := a.binding.Tenant.ReadSnapshot(t.Context(), a.admitted.RunID)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range stored.Nodes {
		if row.Status != runstate.StatusDone || row.Outcome != runstate.NodeCancelled || row.ClaimedBy != "" {
			t.Fatalf("job %s settled as %s/%s claimed by %q, want cancelled and released", row.Ref.NodeID, row.Status, row.Outcome, row.ClaimedBy)
		}
	}
}

func TestOwnerSettlesAJobWhoseRunWasCancelledBeforeItsExecutionWasAuthorized(t *testing.T) {
	award := newLocalAward(t, settlePlan(), pipelineAdmission{})
	award.adoptLikeTheRunner(func(ctx context.Context, _ runstate.ReconciledNode) error {
		award.cancelRun(ctx, t)
		return nil
	})
	completion, err := award.run(t.Context(), t)
	award.requireCancelled(t, err, completion.Outcome)
}

type queuedAdmission struct {
	queued    chan struct{}
	cancelled chan struct{}
}

func (m queuedAdmission) Acquire(ctx context.Context, _ wingwire.AdmissionRequest, queued func(wingwire.Queued)) (nodehost.Lease, error) {
	queued(wingwire.Queued{Position: 1})
	close(m.queued)
	select {
	case <-m.cancelled:
		return nil, fmt.Errorf("wingd: run cancellation committed: %w", context.Canceled)
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

func TestOwnerSettlesAJobQueuedForTheMachineWhenItsRunIsCancelled(t *testing.T) {
	machine := queuedAdmission{queued: make(chan struct{}), cancelled: make(chan struct{})}
	award := newLocalAward(t, settlePlan(), machine)
	award.adoptLikeTheRunner(nil)
	award.binding.Store.SetRunCancellationObserver(func(context.Context, store.Team, string) error {
		close(machine.cancelled)
		return nil
	})
	finished := make(chan error, 1)
	var completion nodehost.RunCompletion
	go func() {
		var err error
		completion, err = award.run(t.Context(), t)
		finished <- err
	}()
	<-machine.queued
	award.cancelRun(t.Context(), t)
	award.requireCancelled(t, <-finished, completion.Outcome)
}

func TestOwnerSettlesAQueuedJobOfACancelledRunWhileItsHostIsEnding(t *testing.T) {
	machine := queuedAdmission{queued: make(chan struct{}), cancelled: make(chan struct{})}
	award := newLocalAward(t, settlePlan(), machine)
	award.adoptLikeTheRunner(nil)
	ctx, endHost := context.WithCancel(t.Context())
	finished := make(chan error, 1)
	go func() {
		_, err := award.run(ctx, t)
		finished <- err
	}()
	<-machine.queued
	award.cancelRun(t.Context(), t)
	endHost()
	<-finished
	award.requireSettled(t)
}

func TestOwnerStopsCleanlyWhenItsReconcileArrivesAfterTheRunWasCancelled(t *testing.T) {
	refused := make(chan int, 1)
	var held atomic.Bool
	var award *localAward
	award = newLocalAward(t, settlePlan(), pipelineAdmission{}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/jobs/leaf/reconcile") || !held.CompareAndSwap(false, true) {
				next.ServeHTTP(w, r)
				return
			}
			award.cancelRun(r.Context(), t)
			recorder := httptest.NewRecorder()
			next.ServeHTTP(recorder, r)
			refused <- recorder.Code
			for key, values := range recorder.Header() {
				w.Header()[key] = values
			}
			w.WriteHeader(recorder.Code)
			_, _ = w.Write(recorder.Body.Bytes())
		})
	})
	award.adoptLikeTheRunner(nil)
	completion, err := award.run(t.Context(), t)
	if code := <-refused; code < http.StatusBadRequest {
		t.Fatalf("the reconcile sent after the cancellation answered %d, want a refusal", code)
	}
	award.requireCancelled(t, err, completion.Outcome)
}

func TestOwnerSettlesAClaimWhoseReconcileResponseItsRunsCancellationLost(t *testing.T) {
	var lost atomic.Bool
	var award *localAward
	award = newLocalAward(t, settlePlan(), pipelineAdmission{}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/jobs/leaf/reconcile") || !lost.CompareAndSwap(false, true) {
				next.ServeHTTP(w, r)
				return
			}
			next.ServeHTTP(httptest.NewRecorder(), r)
			award.cancelRun(r.Context(), t)
			panic(http.ErrAbortHandler)
		})
	})
	award.adoptLikeTheRunner(nil)
	// safety: the claim's lease is minutes long, so this bound fails a run that waits for the reaper to settle it.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	completion, err := award.run(ctx, t)
	if !lost.Load() {
		t.Fatal("the reconcile response was never lost")
	}
	award.requireCancelled(t, err, completion.Outcome)
}

func TestHostShutdownDuringAClaimReadLeavesTheClaimToRequeue(t *testing.T) {
	ctx, endHost := context.WithCancel(t.Context())
	defer endHost()
	var admitted, interrupted atomic.Bool
	award := newLocalAward(t, settlePlan(), pipelineAdmission{}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/local-host/may-start") {
				admitted.Store(true)
			}
			if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/local-host/nodes/leaf") && admitted.Load() && interrupted.CompareAndSwap(false, true) {
				endHost()
				<-r.Context().Done()
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	award.adoptLikeTheRunner(nil)
	if _, err := award.run(ctx, t); err == nil {
		t.Fatal("a host shut down during its claim read reported success")
	}
	if !interrupted.Load() {
		t.Fatal("the executor's claim read was never interrupted")
	}
	ref := runspec.NodeRef{RunID: runspec.RunID(award.admitted.RunID), NodeID: "leaf"}
	row, err := award.binding.Tenant.ReadNode(t.Context(), ref)
	if err != nil || row.Status != runstate.StatusPending || row.Outcome != "" || row.ClaimedBy == "" || row.CancelRequestedAt != nil {
		t.Fatalf("shutdown settled the claim: %+v, %v; want it still claimed", row, err)
	}
	award.expireClaim(t.Context(), t, "leaf")
	row, err = award.binding.Tenant.ReadNode(t.Context(), ref)
	if err != nil || row.Status != runstate.StatusPending || row.Outcome != "" || row.ClaimedBy != "" {
		t.Fatalf("the lapsed claim did not requeue: %+v, %v", row, err)
	}
}

type releaseFailingAdmission struct {
	award     **localAward
	t         *testing.T
	cancelled chan struct{}
	detail    string
}

func (m releaseFailingAdmission) Acquire(ctx context.Context, _ wingwire.AdmissionRequest, _ func(wingwire.Queued)) (nodehost.Lease, error) {
	(*m.award).cancelRun(ctx, m.t)
	close(m.cancelled)
	return releaseFailingLease{cancelled: m.cancelled, detail: m.detail}, nil
}

type releaseFailingLease struct {
	cancelled chan struct{}
	detail    string
}

func (releaseFailingLease) Token() string { return "release-failing" }
func (l releaseFailingLease) Release() error {
	return errors.New("machine admission release failed" + l.detail)
}

func (l releaseFailingLease) Watch(_ func(wingwire.Evicted), stopped func(wingwire.Cancel)) error {
	<-l.cancelled
	stopped(wingwire.Cancel{Reason: "run cancellation committed"})
	return nil
}

func TestCancelledJobFailuresReachTheHostResultWithoutStoppingSettlement(t *testing.T) {
	var award *localAward
	machine := releaseFailingAdmission{award: &award, t: t, cancelled: make(chan struct{})}
	award = newLocalAward(t, settlePlan(), machine, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/local-host/nodes/leaf/transition") {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				if strings.Contains(string(body), `"cause":"report"`) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte(`{"error":{"code":"internal","message":"holder report refused by test"}}`))
					return
				}
				r.Body = io.NopCloser(bytes.NewReader(body))
			}
			next.ServeHTTP(w, r)
		})
	})
	award.adoptLikeTheRunner(nil)
	completion, err := award.run(t.Context(), t)
	if completion.Outcome != string(runstate.RunCancelled) {
		t.Fatalf("run ended %q: %v; want cancelled", completion.Outcome, err)
	}
	if err == nil || !strings.Contains(err.Error(), "machine admission release failed") || !strings.Contains(err.Error(), "holder report refused by test") {
		t.Fatalf("the host result lost the job's failures: %v", err)
	}
	award.requireSettled(t)
}

func TestOwnerTreatsAClaimTheReaperSettledFirstAsSettled(t *testing.T) {
	var lost, reaped atomic.Bool
	var award *localAward
	award = newLocalAward(t, settlePlan(), pipelineAdmission{}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/jobs/leaf/reconcile") && lost.CompareAndSwap(false, true) {
				next.ServeHTTP(httptest.NewRecorder(), r)
				award.cancelRun(r.Context(), t)
				panic(http.ErrAbortHandler)
			}
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/local-host/nodes/leaf/transition") && !reaped.Load() {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				if strings.Contains(string(body), `"cause":"cancel"`) && reaped.CompareAndSwap(false, true) {
					award.expireClaim(r.Context(), t, "leaf")
				}
				r.Body = io.NopCloser(bytes.NewReader(body))
			}
			next.ServeHTTP(w, r)
		})
	})
	award.adoptLikeTheRunner(nil)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	completion, err := award.run(ctx, t)
	if !reaped.Load() {
		t.Fatal("the reaper never settled the claim before the owner's cancel")
	}
	award.requireCancelled(t, err, completion.Outcome)
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestCancelledJobAdmissionReleaseFailureReachesTheHostResultWhenItsReportSucceeds(t *testing.T) {
	var award *localAward
	machine := releaseFailingAdmission{award: &award, t: t, cancelled: make(chan struct{})}
	award = newLocalAward(t, settlePlan(), machine)
	award.adoptLikeTheRunner(nil)
	completion, err := award.run(t.Context(), t)
	if completion.Outcome != string(runstate.RunCancelled) {
		t.Fatalf("run ended %q: %v; want cancelled", completion.Outcome, err)
	}
	if err == nil || !strings.Contains(err.Error(), "machine admission release failed") {
		t.Fatalf("the host result lost the job's admission release failure: %v", err)
	}
	award.requireSettled(t)
}

func TestCancelledJobFailuresAreMaskedInTheHostLogAndResult(t *testing.T) {
	const secret = "cancelled-job-mask-fixture"
	logs := &lockedBuffer{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	var award *localAward
	machine := releaseFailingAdmission{award: &award, t: t, cancelled: make(chan struct{}), detail: ": token " + secret}
	award = newLocalAward(t, settlePlan(), machine, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/local-host/nodes/leaf/transition") {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				if strings.Contains(string(body), `"cause":"report"`) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte(`{"error":{"code":"internal","message":"holder report refused by test"}}`))
					return
				}
				r.Body = io.NopCloser(bytes.NewReader(body))
			}
			next.ServeHTTP(w, r)
		})
	})
	masker := secrets.NewMasker()
	masker.Register(secret)
	masks := nodehost.NewMaskRegistry(masker)
	award.services.Config.Masks, award.services.Config.Processes.Masks = masks, masks
	award.adoptLikeTheRunner(nil)
	completion, err := award.run(t.Context(), t)
	if completion.Outcome != string(runstate.RunCancelled) || err == nil || !strings.Contains(err.Error(), "machine admission release failed") {
		t.Fatalf("run ended %q: %v; want cancelled with the release failure", completion.Outcome, err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("the host result carries the job's secret: %v", err)
	}
	if !strings.Contains(logs.String(), "cancelled job did not settle cleanly") {
		t.Fatalf("the settle failure was not logged: %s", logs.String())
	}
	if strings.Contains(logs.String(), secret) {
		t.Fatalf("the host log carries the job's secret: %s", logs.String())
	}
}
