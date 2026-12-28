package nodehost

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/lease"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	wingdclient "github.com/sparkwing-dev/sparkwing/internal/wingd/client"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

type skipAdmissionJob struct {
	skipIf                []string
	memo, noMemo, metered bool
	hit                   bool
}

type skipAdmissionRecord struct {
	outcome     runstate.NodeState
	reason      string
	failure     string
	bodySkipped string
	attempt     runspec.AttemptOrdinal
	diagnostics []string
	bodies      int
}

type skipAdmissionFixture struct {
	input   NodeInput
	host    ClaimedNodeHost
	store   *acquiredClaimStore
	machine *fakeDaemon

	mu          sync.Mutex
	calls       []string
	diagnostics []string
	bodies      int
	tries       int
	waits       int
}

func (f *skipAdmissionFixture) evaluated() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func (f *skipAdmissionFixture) admissions() (tries, waits int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tries, f.waits
}

func (f *skipAdmissionFixture) record(t *testing.T) skipAdmissionRecord {
	t.Helper()
	if len(f.store.changes) != 2 {
		t.Fatalf("job recorded %d transitions, want one start and one report: %+v", len(f.store.changes), f.store.changes)
	}
	report := f.store.changes[1].Extra
	return skipAdmissionRecord{
		outcome: report.Result.Outcome, reason: report.Result.Reason, failure: report.Result.MaskedError,
		bodySkipped: report.BodySkipped, attempt: f.store.row.Attempt, diagnostics: f.diagnostics, bodies: f.bodies,
	}
}

func newSkipAdmissionFixture(t *testing.T, tc skipAdmissionJob, full bool, eval func(context.Context, string) (any, error)) *skipAdmissionFixture {
	t.Helper()
	f := &skipAdmissionFixture{machine: newFakeDaemon()}
	if full {
		f.machine.hostGate = make(chan struct{})
	}
	f.input, f.store, f.host, _ = claimedNodeFixture(t, func(input *NodeInput, deps *ExecutorDependencies) {
		job := input.Accepted.Plan.Jobs[0]
		job.Closures.SkipIf = tc.skipIf
		// safety: a budget past the 10s claim cancellation poll makes that poll race with the unlocked fake store.
		job.SkipIfBudgetMS = new(int64(1))
		if tc.memo {
			job.Memo = &nodewire.MemoSpec{}
			job.Closures.MemoKey = "memo-key"
		}
		executorChangeJob(t, input, deps.Store.(*executorStore), job)
		var spec runspec.Spec
		if err := json.Unmarshal(input.Accepted.Spec, &spec); err != nil {
			t.Fatal(err)
		}
		spec.Request.Request.Team = "team"
		spec.Resolved.Settings.Options.NoMemo.Value = tc.noMemo
		input.Accepted.Spec, _ = json.Marshal(spec)
		plan := input.Accepted.Plan
		value := []byte(`{"value":3}`)
		backend := newMemoBackend(blob.MemoHit{}, map[blob.Digest][]byte{outputDigest(value): value})
		if tc.hit {
			backend.hit = blob.MemoHit{Found: true, Output: runspec.Optional[blob.Digest]{Set: true, Value: outputDigest(value)}}
		}
		deps.BindStorage = func(_ context.Context, input NodeInput) (StorageBinding, error) {
			attempt := runspec.AttemptIdentity{Team: "team", RunID: input.Accepted.RunID, NodeID: input.NodeID, Attempt: int64(input.Attempt), Generation: int64(input.Generation)}
			return StorageBinding{Bytes: backend, Records: backend, Authority: blob.Authority{
				CapabilityRef: "attempt-storage", Principal: "executor", Repo: "example.com/acme/repo",
				Attempt: runspec.Optional[runspec.AttemptIdentity]{Set: true, Value: attempt},
				Ref:     blob.RefFacts{Scope: blob.RefScope{Writer: "executor"}},
			}}, nil
		}
		deps.Log = func(_ context.Context, _ NodeInput, frame nodewire.FrameLog) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if frame.Event == "skip_if_timeout" {
				f.diagnostics = append(f.diagnostics, strings.Join([]string{frame.Level, frame.Event, frame.Message, string(frame.Attrs)}, "|"))
			}
			return nil
		}
		deps.Start = func(context.Context, NodeInput, ExecutorActivity) (ExecutorProcess, error) {
			return &executorProcess{
				plan: plan, result: nodewire.RunResult{Outcome: "success"},
				onRun: func(context.Context) {
					f.mu.Lock()
					defer f.mu.Unlock()
					f.bodies++
				},
				answer: func(ctx context.Context, req nodewire.Request) (any, error) {
					if req.Op != nodewire.OpEval {
						return nil, nil
					}
					f.mu.Lock()
					f.calls = append(f.calls, req.Closure)
					f.mu.Unlock()
					return eval(ctx, req.Closure)
				},
			}, nil
		}
	})
	compute := &LocalAdmission{Daemon: admissionAcquireFunc(func(ctx context.Context, req wingwire.AdmissionRequest, queued func(wingwire.Queued)) (Lease, error) {
		f.mu.Lock()
		if req.NonBlocking {
			f.tries++
		} else {
			f.waits++
		}
		f.mu.Unlock()
		if req.NonBlocking && full {
			return nil, &wingdclient.AdmissionError{Key: "capacity", Policy: wingwire.PolicyFail}
		}
		return f.machine.Acquire(ctx, req, queued)
	})}
	f.host.Admission = ComposeStartGate(&capacityProbe{admit: func(context.Context) (runstate.AcquireSlotResponse, error) {
		return runstate.AcquireSlotResponse{Kind: runstate.AcquireGranted}, nil
	}}, compute, true)
	f.host.Admission.billing = func(context.Context, NodeInput) *capability.BillingProvenance {
		return &capability.BillingProvenance{Metered: tc.metered}
	}
	return f
}

func TestSkipIfIsDecidedBeforeAndAfterWaitingForTheMachine(t *testing.T) {
	const timeout = `warn|skip_if_timeout|SkipIf predicate exceeded its budget; continuing without skipping|{"predicate":0}`
	success := skipAdmissionRecord{outcome: runstate.NodeSuccess, attempt: 5, bodies: 1}
	skipped := skipAdmissionRecord{outcome: runstate.NodeSkipped, reason: "skip_if", attempt: 5}
	broken := skipAdmissionRecord{outcome: runstate.NodeFailed, reason: "sdk_error", failure: "predicate broke", attempt: 5}
	timedOut := func(record skipAdmissionRecord, times int) *skipAdmissionRecord {
		record.diagnostics = slices.Repeat([]string{timeout}, times)
		return &record
	}
	for _, tc := range []struct {
		name                string
		job                 skipAdmissionJob
		want                skipAdmissionRecord
		afterWait           *skipAdmissionRecord
		idle, early, queued []string
		waits               bool
	}{
		{name: "skip", job: skipAdmissionJob{skipIf: []string{"true"}}, want: skipped, idle: []string{"true"}, early: []string{"true"}},
		{name: "run", job: skipAdmissionJob{skipIf: []string{"false"}}, want: success, idle: []string{"false"}, early: []string{"false"}, queued: []string{"false"}, waits: true},
		{name: "skip after the wait", job: skipAdmissionJob{skipIf: []string{"then true"}}, want: success, afterWait: &skipped, idle: []string{"then true"}, early: []string{"then true"}, queued: []string{"then true"}, waits: true},
		{name: "error after the wait", job: skipAdmissionJob{skipIf: []string{"then error"}}, want: success, afterWait: &broken, idle: []string{"then error"}, early: []string{"then error"}, queued: []string{"then error"}, waits: true},
		{name: "timeout after the wait", job: skipAdmissionJob{skipIf: []string{"then slow"}}, want: success, afterWait: timedOut(success, 1), idle: []string{"then slow"}, early: []string{"then slow"}, queued: []string{"then slow"}, waits: true},
		{name: "timeout", job: skipAdmissionJob{skipIf: []string{"slow"}}, want: *timedOut(success, 1), afterWait: timedOut(success, 2), idle: []string{"slow"}, early: []string{"slow"}, queued: []string{"slow"}, waits: true},
		{name: "timeout then skip", job: skipAdmissionJob{skipIf: []string{"slow", "true"}}, want: *timedOut(skipped, 1), idle: []string{"slow", "true"}, early: []string{"slow", "true"}},
		{name: "error", job: skipAdmissionJob{skipIf: []string{"error"}}, want: broken, idle: []string{"error"}, early: []string{"error"}},
		{name: "cancel", job: skipAdmissionJob{skipIf: []string{"cancel"}}, want: skipAdmissionRecord{outcome: runstate.NodeCancelled, reason: "cancel_requested", failure: "cancellation requested: run cancelled", attempt: 5}, idle: []string{"cancel"}, early: []string{"cancel"}},
		{name: "skip hides memo hit", job: skipAdmissionJob{skipIf: []string{"true"}, memo: true, hit: true}, want: skipped, idle: []string{"true"}, early: []string{"true"}},
		{name: "memo hit after predicate", job: skipAdmissionJob{skipIf: []string{"false"}, memo: true, hit: true}, want: skipAdmissionRecord{outcome: runstate.NodeMemoized, bodySkipped: "memo", attempt: 5}, idle: []string{"false", "memo-key"}, early: []string{"false", "memo-key"}},
		{name: "memo miss after predicate", job: skipAdmissionJob{skipIf: []string{"false"}, memo: true}, want: success, idle: []string{"false", "memo-key"}, early: []string{"false", "memo-key"}, queued: []string{"false", "memo-key"}, waits: true},
		{name: "memo disabled", job: skipAdmissionJob{skipIf: []string{"false"}, memo: true, noMemo: true}, want: success, idle: []string{"false", "memo-key"}, early: []string{"false"}, queued: []string{"false", "memo-key"}, waits: true},
		{name: "metered", job: skipAdmissionJob{skipIf: []string{"true"}, metered: true}, want: skipped, idle: []string{"true"}, queued: []string{"true"}, waits: true},
	} {
		for _, full := range []bool{false, true} {
			t.Run(tc.name+map[bool]string{false: "/idle", true: "/full"}[full], func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					ctx, cancel := context.WithCancelCause(t.Context())
					defer cancel(nil)
					var f *skipAdmissionFixture
					f = newSkipAdmissionFixture(t, tc.job, full, func(ctx context.Context, closure string) (any, error) {
						if later, ok := strings.CutPrefix(closure, "then "); ok {
							closure = "false"
							if len(f.evaluated()) > 1 {
								closure = later
							}
						}
						switch closure {
						case "slow":
							<-ctx.Done()
							return nil, context.Cause(ctx)
						case "cancel":
							cancel(&lease.CancelError{Reason: "run cancelled"})
							<-ctx.Done()
							return nil, context.Cause(ctx)
						case "error":
							return nodewire.EvalResult{Error: &apierr.Error{Code: apierr.SDKError, Message: "predicate broke"}}, nil
						case "memo-key":
							if tc.job.hit {
								return nodewire.EvalResult{Value: json.RawMessage(`"key"`)}, nil
							}
							return nodewire.EvalResult{Value: json.RawMessage("null")}, nil
						}
						return nodewire.EvalResult{Value: json.RawMessage(closure)}, nil
					})
					done := make(chan error, 1)
					go func() { done <- f.host.Execute(ctx, f.input) }()
					var err error
					waited := false
					var admitted *time.Time
					select {
					case err = <-done:
					case <-f.machine.queued:
						waited = true
						if early := f.evaluated(); !slices.Equal(early, tc.early) {
							t.Errorf("evaluated %q before queueing for the machine, want %q", early, tc.early)
						}
						time.Sleep(time.Second)
						if !tc.job.metered {
							admitted = new(time.Now().UTC())
						}
						close(f.machine.hostGate)
						err = <-done
					}
					wantCalls := tc.idle
					if full {
						wantCalls = slices.Concat(tc.early, tc.queued)
					}
					if calls := f.evaluated(); !slices.Equal(calls, wantCalls) {
						t.Errorf("evaluated %q, want %q", calls, wantCalls)
					}
					want := tc.want
					if full && tc.afterWait != nil {
						want = *tc.afterWait
					}
					if wantErr := want.failure != ""; (err != nil) != wantErr {
						t.Errorf("execution error = %v, want error %t", err, wantErr)
					}
					if got := f.record(t); !reflect.DeepEqual(got, want) {
						t.Errorf("recorded %+v, want %+v", got, want)
					}
					if at := f.store.changes[1].Extra.AdmittedAt; !reflect.DeepEqual(at, admitted) {
						t.Errorf("reported machine admission %v, want %v", at, admitted)
					}
					_, granted, released := f.machine.counts()
					wantGrants := 1
					if full && !tc.waits {
						wantGrants = 0
					}
					tries, waits := f.admissions()
					if waited != (full && tc.waits) || granted != wantGrants || released != wantGrants {
						t.Errorf("queued=%t granted=%d released=%d, want queued=%t and %d grants", waited, granted, released, full && tc.waits, wantGrants)
					}
					if full && ((tries == 0) != tc.job.metered || (waits == 1) != tc.waits) || tries+waits == 0 {
						t.Errorf("machine saw %d nonblocking and %d blocking requests", tries, waits)
					}
				})
			})
		}
	}
}

func TestEarlySkipPredicatesShareALimitThatLeavesMemoHitsAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var fixtures []*skipAdmissionFixture
		var done []chan error
		for range 5 {
			f := newSkipAdmissionFixture(t, skipAdmissionJob{skipIf: []string{"true"}}, true, func(context.Context, string) (any, error) {
				<-release
				return nodewire.EvalResult{Value: json.RawMessage("true")}, nil
			})
			finished := make(chan error, 1)
			fixtures, done = append(fixtures, f), append(done, finished)
			go func() { finished <- f.host.Execute(ctx, f.input) }()
			synctest.Wait()
		}
		for i, f := range fixtures {
			wantEarly, wantQueued := 1, 0
			if i == 4 {
				wantEarly, wantQueued = 0, 1
			}
			if early, queued := len(f.evaluated()), len(f.machine.queued); early != wantEarly || queued != wantQueued {
				t.Errorf("job %d: %d early predicates and %d machine waiters, want %d and %d", i, early, queued, wantEarly, wantQueued)
			}
		}
		memo := newSkipAdmissionFixture(t, skipAdmissionJob{memo: true, hit: true}, true, func(context.Context, string) (any, error) {
			return nodewire.EvalResult{Value: json.RawMessage(`"key"`)}, nil
		})
		memoDone := make(chan error, 1)
		go func() { memoDone <- memo.host.Execute(ctx, memo.input) }()
		synctest.Wait()
		if queued := len(memo.machine.queued); queued != 0 {
			t.Error("slow predicates sent a memo hit to the machine queue")
			cancel()
		}
		if err := <-memoDone; err == nil && memo.record(t).outcome != runstate.NodeMemoized {
			t.Errorf("memo hit settled as %s", memo.record(t).outcome)
		}
		close(release)
		if t.Failed() {
			cancel()
			for _, finished := range done {
				<-finished
			}
			return
		}
		for i, finished := range done[:4] {
			if err := <-finished; err != nil {
				t.Errorf("job %d: %v", i, err)
			}
			if got := fixtures[i].record(t).outcome; got != runstate.NodeSkipped {
				t.Errorf("job %d settled as %s", i, got)
			}
		}
		cancel()
		if err := <-done[4]; !errors.Is(err, context.Canceled) {
			t.Errorf("queued job ended with %v", err)
		}
	})
}

func TestAJobWaitingForTheMachineGivesItsProbeSlotBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var done []chan error
		for i := range earlyProbeLimit + 1 {
			f := newSkipAdmissionFixture(t, skipAdmissionJob{skipIf: []string{"false"}}, true, func(context.Context, string) (any, error) {
				return nodewire.EvalResult{Value: json.RawMessage("false")}, nil
			})
			finished := make(chan error, 1)
			done = append(done, finished)
			go func() { finished <- f.host.Execute(ctx, f.input) }()
			synctest.Wait()
			if early, queued := len(f.evaluated()), len(f.machine.queued); early != 1 || queued != 1 {
				t.Errorf("job %d: %d early predicates and %d machine waiters, want 1 and 1", i, early, queued)
			}
		}
		cancel()
		for i, finished := range done {
			if err := <-finished; !errors.Is(err, context.Canceled) {
				t.Errorf("job %d ended with %v", i, err)
			}
		}
	})
}
