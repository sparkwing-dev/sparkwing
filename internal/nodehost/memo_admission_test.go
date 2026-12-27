//go:build unix

package nodehost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/engine"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/lease"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/nodeproto"
	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/releaseasset"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/secrets"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	"github.com/sparkwing-dev/sparkwing/internal/storage"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	wingdclient "github.com/sparkwing-dev/sparkwing/internal/wingd/client"
	"github.com/sparkwing-dev/sparkwing/internal/wingd/localcontroller"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/testsupport/testhome"
)

type memoAdmissionHostStat struct{}

func (memoAdmissionHostStat) Sample() (wingd.HostStat, error) {
	return wingd.HostStat{TotalCores: 2, TotalMemoryBytes: 1 << 30, FreeMemoryBytes: 1 << 30}, nil
}

type memoLocalState struct{}

func (memoLocalState) Ready() error { return nil }

func (memoLocalState) Reconcile(context.Context) (wingd.LocalActivity, error) {
	return wingd.LocalActivity{}, nil
}

func (memoLocalState) Watch(ctx context.Context, _ func(wingd.LocalActivity) error) error {
	<-ctx.Done()
	return nil
}

type memoRunnerPolicy struct{}

func (memoRunnerPolicy) CheckRunner(context.Context, string) error { return nil }

// safety: fixtures seed credentials without the controller's epoch, so they use a second handle on its database.
func memoLocalController(t *testing.T, home string, results store.BlobManifestReader) (*store.Store, wingd.RunStore) {
	t.Helper()
	owner, err := localcontroller.Config{Bind: func(_ context.Context, binding localcontroller.Binding) (localcontroller.Services, error) {
		binding.Controller.RunnerPolicy = memoRunnerPolicy{}
		return localcontroller.Services{
			State:  memoLocalState{},
			HTTP:   localhostwire.LocalHTTP{API: http.NotFoundHandler(), Dashboard: http.NotFoundHandler()},
			Runner: func(ctx context.Context, _ wingd.LocalReports) error { <-ctx.Done(); return ctx.Err() },
		}, nil
	}}.Open(t.Context(), home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Close() })
	if _, err := owner.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	cipher, err := secrets.NewCipher(make([]byte, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	db, err := teststore.OpenExisting(t, filepath.Join(home, "state.db"), teststore.WithClock(time.Now), store.WithPolicies(func(*store.Store) (store.Policies, error) {
		return store.Policies{Intake: hostIntakePolicy{}, ClaimProfiles: hostEnrollment{}, SessionKeys: cipher, ResultBlobs: results}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, owner
}

func memoAdmissionDaemon(t *testing.T, home string, runs wingd.RunStore) (machine *LocalAdmission, queue func(context.Context) (wingwire.QueueState, error), unsaturate, stop func() error) {
	t.Helper()
	t.Setenv("SPARKWING_HOME", home)
	testhome.Set(t, testhome.TempDir(t))
	d, err := wingd.New(wingd.Config{Home: home, Version: "v1.0.0", Sampler: memoAdmissionHostStat{}, HeadroomFraction: -1, Runs: runs})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	select {
	case <-d.Ready():
	case err := <-done:
		cancel()
		t.Fatal(err)
	}
	stop = sync.OnceValue(func() error { cancel(); return <-done })
	t.Cleanup(func() { _ = stop() })
	machine = MachineAdmission(home, "v1.0.0")
	query := machine.Daemon.(machineQueue).QueueState
	held, err := machine.Daemon.Acquire(t.Context(), wingwire.AdmissionRequest{
		RunID: wingwire.HolderRef(wingwire.RemoteRunID("https://remote", "saturate")), Resources: wingwire.HostResources{Cores: 2, MemoryBytes: 1 << 30},
	}, func(wingwire.Queued) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Release() })
	state, err := query(t.Context())
	var cores, memory bool
	for _, resource := range state.Resources {
		cores = cores || resource.Key == "cores" && resource.Held == 2 && resource.Available == 0
		memory = memory || resource.Key == "memory" && resource.Held == 1<<30 && resource.Available == 0
	}
	if err != nil || !cores || !memory || len(state.Holders) != 1 {
		t.Fatalf("fixture did not saturate both budgets: %+v, %v", state.Resources, err)
	}
	return machine, query, held.Release, stop
}

func TestMemoAdmissionOnSaturatedMachine(t *testing.T) {
	for _, tc := range []struct {
		name, record                     string
		callback, runner, cancel, hosted bool
	}{
		{name: "static", record: "hit"},
		{name: "callback", record: "hit", callback: true},
		{name: "runner", record: "hit", callback: true, runner: true},
		{name: "miss"},
		{name: "idle-miss"},
		{name: "hit-after-queue", record: "late-hit"},
		{name: "unverifiable", record: "unverifiable"},
		{name: "cancel", runner: true, cancel: true},
		{name: "hosted", record: "hit", callback: true, runner: true, hosted: true},
		{name: "changed-file"},
		{name: "no-memo"},
		{name: "skip-predicate", record: "hit"},
		{name: "skip-true"},
		{name: "concurrent-probe", record: "hit", callback: true},
		{name: "unauthorized", record: "unauthorized", runner: true},
		{name: "metered-runner", runner: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			objects, directory := nativeStoreObjects(t)
			home := testhome.TempDir(t)
			db, runs := memoLocalController(t, home, storage.BlobManifests{Objects: objects})
			machine, query, unsaturate, stopDaemon := memoAdmissionDaemon(t, home, runs)
			plan := memoAdmissionPlan(tc.callback)
			if tc.name == "skip-predicate" {
				plan.Jobs[0].Closures.SkipIf = []string{"skip-key"}
			}
			if tc.name == "skip-true" {
				plan.Jobs[0].Memo = nil
				plan.Jobs[0].Closures.SkipIf = []string{"skip-true"}
			}
			probing, finishProbe := make(chan struct{}, 4), make(chan struct{})
			finishProbes := sync.OnceFunc(func() { close(finishProbe) })
			earlyProbes := make(map[*storeHostFixture]bool)
			var skipCalls atomic.Int32
			var workspace string
			if tc.name == "changed-file" {
				workspace = createTestRepository(t, map[string]string{"input.txt": "old"})
				plan.Jobs[0].Memo.Input = &nodewire.MemoInput{Kind: "files", Patterns: []string{"input.txt"}}
			}
			request := runspec.Request{
				Version: 1, Team: string(store.DefaultTeam), Pipeline: "memo-admission", Mode: runspec.IntakeExecute, Origin: runspec.OriginTrigger, Dispatch: runspec.DispatchHost,
				Git: runspec.Git{Repository: runspec.Repository{Key: "gh:1"}, SHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}, Source: runspec.Source{Location: runspec.SourceLocation{RemoteURL: "https://example.com/acme/repo.git", PipelineDir: ".sparkwing"}},
			}
			if tc.name == "no-memo" {
				request.Options.NoMemo = runspec.Setting[bool]{Optional: runspec.Optional[bool]{Set: true, Value: true}}
			}
			executor := func(f *storeHostFixture, invalid bool, body func(context.Context)) NodeHost {
				outputs := nativeStoreOutputRecords(t, t.Context(), f, request, objects)
				records := outputs.Records
				if invalid && tc.record == "unauthorized" {
					records = refusingMemoLookup{RecordStore: records}
				}
				host, err := NewNodeExecutor(ExecutorDependencies{
					Store: f.State, Masker: f.Host.Masker, Validation: nodeproto.ValidationContext{Placement: nodeproto.PlacementLocal, Secrets: noV2Secrets{}},
					memoEnvironment: func(context.Context, NodeInput) (procenv.Env, error) {
						return procenv.Build(procenv.Attempt, procenv.Base{Local: true, Captured: os.Environ()}, procenv.Runtime{})
					},
					EnsureEngine: func(_ context.Context, identity engineid.Identity, target releaseasset.Target) (engine.Resolved, error) {
						return engine.Resolved{Identity: identity, Target: target}, nil
					},
					BindStorage: func(ctx context.Context, input NodeInput) (StorageBinding, error) {
						upload, err := outputs.Bind(ctx, input)
						return StorageBinding{Authority: upload.Authority, Records: records, Bytes: &scriptedStorage{
							onPut: outputs.Blobs.Put,
							onGet: func(ctx context.Context, req blob.GetRequest) (blob.VerifiedReader, error) {
								if _, err := f.Tenant.ReadDataBlob(ctx, req.Authority, req.Digest); err != nil {
									return nil, err
								}
								key, err := blob.ObjectKey(req.Authority.Attempt.Value.Team, req.Digest)
								if err != nil {
									return nil, err
								}
								raw, err := os.ReadFile(filepath.Join(directory, filepath.FromSlash(key)))
								if err != nil {
									return nil, err
								}
								return &memoFixtureReader{Reader: bytes.NewReader(raw), valid: !invalid && outputDigest(raw) == req.Digest}, nil
							},
						}}, err
					},
					PublishOutput: outputs.PublishOutput,
					Start: func(context.Context, NodeInput, ExecutorActivity) (ExecutorProcess, error) {
						answer := func(ctx context.Context, req nodewire.Request) (any, error) {
							if req.Op == nodewire.OpEval && req.Closure == "skip-true" {
								skipCalls.Add(1)
							}
							return memoAdmissionCallback(ctx, req)
						}
						if earlyProbes[f] {
							answer = func(ctx context.Context, req nodewire.Request) (any, error) {
								if req.Op == nodewire.OpEval {
									probing <- struct{}{}
									select {
									case <-finishProbe:
									case <-ctx.Done():
										return nil, context.Cause(ctx)
									}
								}
								return memoAdmissionCallback(ctx, req)
							}
						}
						if workspace != "" {
							answer = func(ctx context.Context, req nodewire.Request) (any, error) {
								if req.Op != nodewire.OpRunStep {
									return nil, nil
								}
								if body != nil {
									body(ctx)
								}
								raw, err := os.ReadFile(filepath.Join(workspace, "input.txt"))
								if err != nil {
									return nil, err
								}
								return nodewire.RunResult{Outcome: "success", Output: mustMemoJSON(t, string(raw))}, nil
							}
						}
						return &executorProcess{plan: plan, result: nodewire.RunResult{Outcome: "success", Output: json.RawMessage(`"cached"`)}, onRun: body, answer: answer}, nil
					},
				})
				if err != nil {
					t.Fatal(err)
				}
				return host
			}
			fixture := func() *storeHostFixture {
				f := newStoreHostFixtureForRequest(t, db, plan, request)
				acquire := f.Host.Acquire
				f.Host.Acquire = func(ctx context.Context, input RunInput) (*source.Entry, error) {
					entry, err := acquire(ctx, input)
					if entry != nil {
						entry.Directory = workspace
					}
					return entry, err
				}
				return f
			}
			publishMemo := func() {
				warm := fixture()
				warm.Host.Executor = executor(warm, false, nil)
				if result, err := warm.Host.Run(t.Context(), warm.Input); err != nil || result.Outcome != "success" {
					events, _ := warm.Tenant.ReadStateEvents(t.Context(), warm.Input.RunID, 0, 100)
					for _, event := range events {
						if event.Kind == "job_failed" {
							t.Logf("cache producer failure: %s", event.Payload)
						}
					}
					t.Fatalf("populate cache: %+v, %v", result, err)
				}
			}
			if tc.record != "" && tc.record != "late-hit" {
				publishMemo()
			}

			f := fixture()
			if tc.name == "metered-runner" {
				f.Control.CapabilityPrefix = meteredMemoRunner(t, f)
			}
			ref := runspec.NodeRef{RunID: runspec.RunID(f.Input.RunID), NodeID: "memo"}
			var tries, blocking atomic.Int32
			queued := make(chan struct{}, 1)
			admit := *machine
			admit.Daemon = admissionAcquireFunc(func(ctx context.Context, req wingwire.AdmissionRequest, notify func(wingwire.Queued)) (Lease, error) {
				if req.NonBlocking {
					tries.Add(1)
				} else {
					blocking.Add(1)
				}
				return machine.Daemon.Acquire(ctx, req, notify)
			})
			admit.Queued = func(context.Context, runspec.NodeRef, wingwire.Queued) { queued <- struct{}{} }
			var bodies atomic.Int32
			host := executor(f, tc.record == "unverifiable" || tc.record == "unauthorized", func(ctx context.Context) {
				bodies.Add(1)
				if workspace != "" {
					got, err := os.ReadFile(filepath.Join(workspace, "input.txt"))
					if err != nil || string(got) != "new" {
						t.Errorf("body read %q, %v", got, err)
					}
				}
				state, err := query(ctx)
				want := wingwire.HostResources{Cores: 1.25}
				if err != nil || len(state.Holders) != 1 || state.Holders[0].Resources != want {
					t.Errorf("body ran without its normal reservation: %+v, %v", state.Holders, err)
				}
			})
			compute := &admit
			if tc.hosted {
				compute = nil
			}
			gate := ComposeStartGate(f.Tenant, compute, compute != nil)
			gate.billing = memoFixtureBilling(f.Store)
			execute := func(ctx context.Context) error {
				_, err := f.Host.Run(ctx, f.Input)
				return err
			}
			f.Host.Executor, f.Host.executionAdmission = host, gate
			if tc.runner {
				releaseRemote(t, f, "memo")
				_, input := claimRemote(t, f, "memo")
				claimed := ClaimedNodeHost{
					Admission: gate, Store: f.State, Executor: host, Lease: f.Host.Lease, Masker: f.Host.Masker,
					Acquire: func(_ context.Context, spec source.Spec, _ source.Options) (*source.Entry, error) {
						return &source.Entry{Engine: input.Engine, SHA: spec.SHA, RepoKey: spec.RepoKey}, nil
					},
				}
				input.Entry = nil
				execute = func(ctx context.Context) error { return claimed.Execute(ctx, input) }
			}
			var waitForProbes []func()
			if tc.name == "concurrent-probe" {
				firsts := make([]*storeHostFixture, 4)
				for i := range firsts {
					firsts[i] = fixture()
					earlyProbes[firsts[i]] = true
				}
				defer finishProbes()
				for _, first := range firsts {
					first.Host.Executor = executor(first, false, func(context.Context) {
						t.Error("early memo hit ran its body")
					})
					firstQueued := make(chan struct{}, 1)
					firstAdmission := *machine
					firstAdmission.Queued = func(context.Context, runspec.NodeRef, wingwire.Queued) { firstQueued <- struct{}{} }
					firstGate := ComposeStartGate(first.Tenant, &firstAdmission, true)
					firstGate.billing = memoFixtureBilling(first.Store)
					first.Host.executionAdmission = firstGate
					firstCtx, cancelFirst := context.WithCancel(t.Context())
					defer cancelFirst()
					firstDone := make(chan error, 1)
					go func() {
						_, err := first.Host.Run(firstCtx, first.Input)
						firstDone <- err
					}()
					select {
					case <-probing:
						waitForProbes = append(waitForProbes, func() {
							if err := <-firstDone; err != nil {
								t.Error(err)
							}
							ref := runspec.NodeRef{RunID: runspec.RunID(first.Input.RunID), NodeID: "memo"}
							row, err := first.Tenant.ReadNode(t.Context(), ref)
							if err != nil || row.Outcome != runstate.NodeMemoized {
								t.Errorf("early probe outcome=%s: %v", row.Outcome, err)
							}
						})
					case err := <-firstDone:
						t.Fatalf("job finished without probing: %v", err)
					case <-firstQueued:
						cancelFirst()
						<-firstDone
						t.Fatal("job queued without probing")
					}
				}
			}
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			if tc.name == "idle-miss" {
				if err := unsaturate(); err != nil {
					t.Fatal(err)
				}
			}
			done := make(chan error, 1)
			go func() { done <- execute(ctx) }()
			var err error
			var sawQueue, waitedInAttempt bool
			var beforeGrant time.Time
			select {
			case err = <-done:
			case <-queued:
				sawQueue = true
				if tc.name == "skip-true" && skipCalls.Load() != 0 {
					t.Error("skip predicate already ran before machine admission")
				}
				row, readErr := f.Tenant.ReadNode(ctx, ref)
				waitStatus, wantAttempt := runstate.StatusRunning, runspec.AttemptOrdinal(1)
				if tc.name == "no-memo" || tc.name == "skip-predicate" || tc.name == "skip-true" || tc.name == "concurrent-probe" || tc.name == "metered-runner" {
					waitStatus, wantAttempt = runstate.StatusPending, 0
				}
				waitedInAttempt = waitStatus == runstate.StatusRunning
				if readErr != nil || row.Status != waitStatus || row.Attempt != wantAttempt {
					t.Errorf("queued job status=%s attempt=%d, want %s and %d: %v", row.Status, row.Attempt, waitStatus, wantAttempt, readErr)
				}
				if workspace != "" {
					writeAll(t, workspace, map[string]string{"input.txt": "new"})
				}
				state, queryErr := query(ctx)
				if queryErr != nil || len(state.Waiters) != 1 {
					t.Errorf("missing queued job: %+v, %v", state.Waiters, queryErr)
				}
				if tc.name == "concurrent-probe" {
					finishProbes()
					for _, wait := range waitForProbes {
						wait()
					}
					state, err := query(ctx)
					if err != nil || len(state.Holders) != 1 {
						t.Errorf("probes changed machine holders: %+v, %v", state.Holders, err)
					}
				}
				if tc.record == "late-hit" {
					publishMemo()
				}
				if tc.cancel {
					_, cancelErr := f.Tenant.TransitionRun(ctx, runstate.RunTransition{RunID: ref.RunID, Actor: f.Control, To: runstate.RunCancelled, Cause: runstate.RunCancel})
					if cancelErr != nil {
						t.Error(cancelErr)
					}
					stop()
				} else {
					beforeGrant = time.Now()
					if releaseErr := unsaturate(); releaseErr != nil {
						t.Error(releaseErr)
						stop()
					}
				}
				err = <-done
			}

			want, wantBodies, wantBlocking, wantHolders := runstate.NodeMemoized, int32(0), int32(0), 1
			wantTries := int32(1)
			if tc.hosted || tc.name == "no-memo" || tc.name == "skip-predicate" || tc.name == "skip-true" || tc.name == "metered-runner" {
				wantTries = 0
			}
			if tc.record != "hit" {
				want, wantBodies, wantBlocking, wantHolders = runstate.NodeSuccess, 1, 1, 0
			}
			switch tc.name {
			case "idle-miss":
				wantBlocking = 0
			case "skip-predicate", "concurrent-probe":
				wantBlocking, wantHolders = 1, 0
			case "skip-true":
				want, wantBodies = runstate.NodeSkipped, 0
			}
			if tc.record == "late-hit" {
				want, wantBodies = runstate.NodeMemoized, 0
			}
			if tc.cancel {
				want, wantBodies, wantHolders = runstate.NodeCancelled, 0, 1
				var cancelled *lease.CancelError
				if !errors.As(err, &cancelled) {
					t.Errorf("missing persisted cancellation: %v", err)
				}
			} else if tc.record == "unauthorized" {
				want, wantBodies, wantBlocking, wantHolders = runstate.NodeFailed, 0, 0, 1
				if !errors.Is(err, blob.ErrDigestNotReadable) {
					t.Errorf("record refusal disappeared: %v", err)
				}
			} else if err != nil {
				t.Error(err)
			}
			row, readErr := f.Tenant.ReadNode(t.Context(), ref)
			if readErr != nil || row.Outcome != want || row.Status != runstate.StatusDone || row.ClaimedBy != "" {
				t.Errorf("job did not settle as %s: %+v, %v", want, row, readErr)
			}
			if tc.name == "skip-true" && (skipCalls.Load() != 1 || row.FailureReason != "skip_if") {
				t.Errorf("skip calls=%d, reason=%q", skipCalls.Load(), row.FailureReason)
			}
			switch tc.name {
			case "static", "hit-after-queue", "skip-true", "skip-predicate":
				var outcome, reason string
				var started, finished int64
				err := teststore.SQL(t, db).QueryRowContext(t.Context(), `SELECT outcome, failure_reason, started_at, finished_at
					FROM node_attempts WHERE team=? AND run_id=? AND node_id=? AND attempt=1`, store.DefaultTeam, ref.RunID, ref.NodeID).
					Scan(&outcome, &reason, &started, &finished)
				if err != nil || row.Attempt != 1 || outcome != string(want) || reason != row.FailureReason || finished <= started {
					t.Errorf("attempt=%d outcome=%q reason=%q duration=%dns: %v", row.Attempt, outcome, reason, finished-started, err)
				}
			}
			state, queryErr := query(t.Context())
			if queryErr != nil || tries.Load() != wantTries || blocking.Load() != wantBlocking || bodies.Load() != wantBodies || len(state.Holders) != wantHolders || len(state.Waiters) != 0 || sawQueue != (wantBlocking > 0) {
				t.Errorf("outcome=%s machine tries=%d, blocking=%d, body calls=%d, holders=%+v, waiters=%+v, queued=%t, error=%v",
					row.Outcome, tries.Load(), blocking.Load(), bodies.Load(), state.Holders, state.Waiters, sawQueue, queryErr)
			}
			// safety: stopping the daemon drains the grants it still has to record.
			if err := errors.Join(unsaturate(), stopDaemon()); err != nil {
				t.Error(err)
			}
			if row.Attempt > 0 {
				checkMemoAttemptTimes(t, f, ref, waitedInAttempt && !tc.cancel, beforeGrant)
			}
			if tc.name == "miss" {
				checkMemoAttemptHistory(t, f, fixture(), ref, beforeGrant)
			}
			var intervals int
			err = teststore.SQL(t, db).QueryRowContext(t.Context(), "SELECT count(*) FROM billable_intervals WHERE run_id=? AND node_id=?", ref.RunID, ref.NodeID).Scan(&intervals)
			if err != nil || (intervals > 0) != (tc.name == "metered-runner") {
				t.Errorf("billable intervals for job: %d, %v", intervals, err)
			}
			if workspace != "" {
				for _, check := range []struct {
					input string
					want  runstate.NodeState
				}{{"new", runstate.NodeMemoized}, {"old", runstate.NodeSuccess}} {
					writeAll(t, workspace, map[string]string{"input.txt": check.input})
					repeat := fixture()
					repeat.Host.Executor = executor(repeat, false, nil)
					if _, err := repeat.Host.Run(t.Context(), repeat.Input); err != nil {
						t.Fatal(err)
					}
					ref := runspec.NodeRef{RunID: runspec.RunID(repeat.Input.RunID), NodeID: "memo"}
					row, err := repeat.Tenant.ReadNode(t.Context(), ref)
					if err != nil || row.Outcome != check.want {
						t.Errorf("inputs %q reused outcome %s, want %s: %v", check.input, row.Outcome, check.want, err)
					}
				}
			}
			events, err := f.Tenant.ReadStateEvents(t.Context(), f.Input.RunID, 0, 100)
			if err != nil {
				t.Fatal(err)
			}
			for _, event := range events {
				if event.Kind == "job_ready" && row.FinishedAt != nil {
					t.Logf("ready to completed: %s (queued=%t)", row.FinishedAt.Sub(event.At), sawQueue)
					return
				}
			}
			t.Error("ready or completion timestamp missing")
		})
	}
}

func checkMemoAttemptTimes(t *testing.T, f *storeHostFixture, ref runspec.NodeRef, waited bool, beforeGrant time.Time) {
	t.Helper()
	row, err := f.Tenant.ReadNode(t.Context(), ref)
	if err != nil || row.StartedAt == nil || row.FinishedAt == nil {
		t.Fatalf("settled job has no start or finish: %+v, %v", row, err)
	}
	var started, finished int64
	if err := teststore.SQL(t, f.Store).QueryRowContext(t.Context(), `SELECT started_at, finished_at FROM node_attempts
		WHERE team=? AND run_id=? AND node_id=? AND attempt=?`, store.DefaultTeam, ref.RunID, ref.NodeID, row.Attempt).Scan(&started, &finished); err != nil {
		t.Fatal(err)
	}
	if started != row.StartedAt.UnixNano() || finished != row.FinishedAt.UnixNano() || finished <= started {
		t.Errorf("attempt ran %d to %d, job ran %d to %d", started, finished, row.StartedAt.UnixNano(), row.FinishedAt.UnixNano())
	}
	if waited && started < beforeGrant.UnixNano() {
		t.Errorf("attempt of %s includes at least %s waiting for the machine", time.Duration(finished-started), time.Duration(beforeGrant.UnixNano()-started))
	}
}

func checkMemoAttemptHistory(t *testing.T, f, next *storeHostFixture, ref runspec.NodeRef, beforeGrant time.Time) {
	t.Helper()
	if _, err := teststore.Exec(t.Context(), f.Store, "UPDATE node_attempts SET executor_kind='local' WHERE run_id=?", ref.RunID); err != nil {
		t.Fatal(err)
	}
	row, err := f.Tenant.ReadNode(t.Context(), ref)
	if err != nil {
		t.Fatal(err)
	}
	longest := row.FinishedAt.Sub(beforeGrant).Milliseconds() + 1
	p99, samples, err := f.Tenant.RecentLocalAttemptHistory(t.Context(), next.Input.RunID, string(ref.NodeID))
	if err != nil || samples != 1 || p99 > longest {
		t.Errorf("history expects %d ms from %d samples, want at most %d ms from one: %v", p99, samples, longest, err)
	}
	mean, err := f.Tenant.RecentLocalJobDurations(t.Context(), next.Input.RunID)
	if err != nil || mean[string(ref.NodeID)] == 0 || mean[string(ref.NodeID)] > longest {
		t.Errorf("job ranks by %d ms, want 1 to %d ms: %v", mean[string(ref.NodeID)], longest, err)
	}
}

func memoAdmissionPlan(callback bool) nodewire.PlanDoc {
	job := nodewire.JobSpec{
		ID: "memo", Steps: []nodewire.StepSpec{{ID: "body"}}, ResultStep: "body", Cores: new(1.25),
		Memo: &nodewire.MemoSpec{Input: &nodewire.MemoInput{Kind: "parts", Parts: []any{"key"}}},
	}
	if callback {
		job.Memo.Input = nil
		job.Closures.MemoKey = "memo-key"
	}
	return nodewire.PlanDoc{Jobs: []nodewire.JobSpec{job}}
}

func memoAdmissionCallback(_ context.Context, req nodewire.Request) (any, error) {
	if req.Op != nodewire.OpEval {
		return nil, nil
	}
	if req.Closure == "skip-true" {
		return nodewire.EvalResult{Value: json.RawMessage("true")}, nil
	}
	if req.Closure == "skip-key" {
		return nodewire.EvalResult{Value: json.RawMessage("false")}, nil
	}
	if req.Closure != "memo-key" {
		return nil, fmt.Errorf("unexpected closure %q", req.Closure)
	}
	return nodewire.EvalResult{Value: json.RawMessage(`"key"`)}, nil
}

type memoFixtureReader struct {
	*bytes.Reader
	valid bool
}

func (r *memoFixtureReader) Verified() bool { return r.valid && r.Len() == 0 }
func (*memoFixtureReader) Close() error     { return nil }

type refusingMemoLookup struct{ blob.RecordStore }

func (refusingMemoLookup) LookupMemo(context.Context, blob.MemoLookup) (blob.MemoHit, error) {
	return blob.MemoHit{}, blob.ErrDigestNotReadable
}

func memoFixtureBilling(db *store.Store) func(context.Context, NodeInput) *capability.BillingProvenance {
	return func(ctx context.Context, input NodeInput) *capability.BillingProvenance {
		p, err := db.AsOperator().ResolveAuthority(ctx, executorActor(input).Authority)
		if err != nil {
			return nil
		}
		return p.Capability.Billing
	}
}

func meteredMemoRunner(t *testing.T, f *storeHostFixture) string {
	t.Helper()
	if _, err := f.Tenant.RecordCreditGrant(t.Context(), store.CreditGrantRequest{Kind: store.CreditGrantFree, AmountMicro: 100000000, Reference: "memo-fixture", CreatedBy: "fixture"}); err != nil {
		t.Fatal(err)
	}
	table := store.CreditRateTable{{Cores: 2, MicroPerSecond: 2}}
	teststore.SeedCreditRates(t, f.Store, table)
	principal, err := f.Store.AsOperator().ResolveAuthority(t.Context(), f.Control.Authority)
	if err != nil {
		t.Fatal(err)
	}
	credential := principal.Capability
	credential.RootMetered = true
	record := mustMemoJSON(t, store.CapabilityRecord{Version: 1, Value: credential})
	if _, err := teststore.Exec(t.Context(), f.Store, "UPDATE capabilities SET metered=1, authority_json=? WHERE prefix=?", record, credential.Prefix); err != nil {
		t.Fatal(err)
	}
	return credential.Prefix
}

func TestMemoAdmissionRunsIdleCallbackSessionsConcurrently(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		sessions := make(chan struct{}, 3)
		machine := newFakeDaemon()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var done []<-chan error
		for range 3 {
			input, _, host, _ := claimedNodeFixture(t, func(input *NodeInput, deps *ExecutorDependencies) {
				job := input.Accepted.Plan.Jobs[0]
				job.Memo = &nodewire.MemoSpec{}
				job.Closures.MemoKey = "memo-key"
				executorChangeJob(t, input, deps.Store.(*executorStore), job)
				deps.Start = func(context.Context, NodeInput, ExecutorActivity) (ExecutorProcess, error) {
					sessions <- struct{}{}
					<-release
					return &executorProcess{plan: input.Accepted.Plan, answer: func(_ context.Context, req nodewire.Request) (any, error) {
						if req.Op == nodewire.OpEval {
							return nodewire.EvalResult{Value: json.RawMessage("null")}, nil
						}
						return nil, nil
					}}, nil
				}
			})
			host.Admission = ComposeStartGate(&capacityProbe{admit: func(context.Context) (runstate.AcquireSlotResponse, error) {
				return runstate.AcquireSlotResponse{Kind: runstate.AcquireGranted}, nil
			}}, &LocalAdmission{Daemon: machine}, true)
			host.Admission.billing = func(context.Context, NodeInput) *capability.BillingProvenance {
				return &capability.BillingProvenance{}
			}
			finished := make(chan error, 1)
			done = append(done, finished)
			go func() { finished <- host.Execute(ctx, input) }()
		}
		synctest.Wait()
		if live, _, _ := machine.counts(); len(sessions) != 3 || live != 3 {
			t.Errorf("idle callbacks started %d SDK sessions under %d machine leases, want 3 under 3", len(sessions), live)
		}
		close(release)
		cancel()
		for _, finished := range done {
			<-finished
		}
	})
}

func TestMemoAdmissionBusyPreparationLetsAnAwaitedChildQueueNormally(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		machine := newFakeDaemon()
		machine.hostGate = make(chan struct{})
		admit := &LocalAdmission{Daemon: admissionAcquireFunc(func(ctx context.Context, req wingwire.AdmissionRequest, queued func(wingwire.Queued)) (Lease, error) {
			if req.NonBlocking {
				select {
				case <-machine.hostGate:
				default:
					return nil, &wingdclient.AdmissionError{Key: "capacity", Policy: wingwire.PolicyFail}
				}
			}
			return machine.Acquire(ctx, req, queued)
		})}
		node := func(eval func(context.Context, nodewire.Request) (any, error)) (NodeInput, ClaimedNodeHost) {
			input, _, host, _ := claimedNodeFixture(t, func(input *NodeInput, deps *ExecutorDependencies) {
				job := input.Accepted.Plan.Jobs[0]
				job.Memo = &nodewire.MemoSpec{}
				job.Closures.MemoKey = "memo-key"
				executorChangeJob(t, input, deps.Store.(*executorStore), job)
				deps.Start = func(context.Context, NodeInput, ExecutorActivity) (ExecutorProcess, error) {
					return &executorProcess{
						plan: input.Accepted.Plan, result: nodewire.RunResult{Outcome: "success"}, answer: eval,
					}, nil
				}
			})
			host.Admission = ComposeStartGate(&capacityProbe{admit: func(context.Context) (runstate.AcquireSlotResponse, error) {
				return runstate.AcquireSlotResponse{Kind: runstate.AcquireGranted}, nil
			}}, admit, true)
			host.Admission.billing = func(context.Context, NodeInput) *capability.BillingProvenance {
				return &capability.BillingProvenance{}
			}
			return input, host
		}
		childKeys := 0
		child, childHost := node(func(_ context.Context, req nodewire.Request) (any, error) {
			if req.Op != nodewire.OpEval {
				return nil, nil
			}
			childKeys++
			if live, _, _ := machine.counts(); live != 1 {
				t.Errorf("child evaluated its key with %d machine leases", live)
			}
			return nodewire.EvalResult{Value: json.RawMessage("null")}, nil
		})
		awaitChild := func(ctx context.Context) error {
			childDone := make(chan error, 1)
			go func() { childDone <- childHost.Execute(ctx, child) }()
			return <-childDone
		}
		parentKeys := 0
		parent, parentHost := node(func(_ context.Context, req nodewire.Request) (any, error) {
			if req.Op != nodewire.OpEval {
				return nil, nil
			}
			parentKeys++
			return nodewire.EvalResult{Value: json.RawMessage("null")}, nil
		})
		acquire := parentHost.Acquire
		parentHost.Acquire = func(ctx context.Context, spec source.Spec, options source.Options) (*source.Entry, error) {
			if err := awaitChild(ctx); err != nil {
				return nil, err
			}
			return acquire(ctx, spec, options)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- parentHost.Execute(ctx, parent) }()
		synctest.Wait()
		if parentKeys != 0 || childKeys != 0 || len(machine.queued) != 1 {
			t.Errorf("before granting the child: parent keys=%d, child keys=%d, machine waiters=%d", parentKeys, childKeys, len(machine.queued))
		}
		close(machine.hostGate)
		synctest.Wait()
		select {
		case err := <-done:
			if err != nil || childKeys != 1 || parentKeys != 2 {
				t.Errorf("child keys=%d parent keys=%d: %v", childKeys, parentKeys, err)
			}
		default:
			t.Error("awaited child stalled behind the parent's probe")
		}
	})
}
