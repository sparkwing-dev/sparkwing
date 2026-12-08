//go:build unix

package nodehost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/engine"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/lease"
	"github.com/sparkwing-dev/sparkwing/internal/nodeproto"
	"github.com/sparkwing-dev/sparkwing/internal/releaseasset"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	"github.com/sparkwing-dev/sparkwing/internal/storage"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/testsupport/testhome"
)

type memoAdmissionHostStat struct{}

func (memoAdmissionHostStat) Sample() (wingd.HostStat, error) {
	return wingd.HostStat{TotalCores: 2, TotalMemoryBytes: 1 << 30, FreeMemoryBytes: 1 << 30}, nil
}

func memoAdmissionDaemon(t *testing.T, db *store.Store) (*LocalAdmission, func(context.Context) (wingwire.QueueState, error), func() error) {
	t.Helper()
	home := testhome.TempDir(t)
	t.Setenv("SPARKWING_HOME", home)
	testhome.Set(t, testhome.TempDir(t))
	d, err := wingd.New(wingd.Config{Home: home, Version: "v1.0.0", Sampler: memoAdmissionHostStat{}, HeadroomFraction: -1, AdmissionStore: db})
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
	t.Cleanup(func() { cancel(); _ = <-done })
	machine := MachineAdmission(home, "v1.0.0")
	query := machine.Daemon.(machineQueue).QueueState
	held, err := machine.Daemon.Acquire(t.Context(), wingwire.AdmissionRequest{
		RunID: "saturate", Resources: wingwire.HostResources{Cores: 2, MemoryBytes: 1 << 30},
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
	return machine, query, held.Release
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
		{name: "unverifiable", record: "unverifiable"},
		{name: "cancel", runner: true, cancel: true},
		{name: "hosted", record: "hit", callback: true, runner: true, hosted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			objects, directory := nativeStoreObjects(t)
			db := openStore(t, teststore.WithClock(time.Now), store.WithPolicies(func(*store.Store) (store.Policies, error) {
				return store.Policies{ResultBlobs: storage.BlobManifests{Objects: objects}}, nil
			}))
			machine, query, unsaturate := memoAdmissionDaemon(t, db)
			plan := memoAdmissionPlan(tc.callback)
			request := runspec.Request{
				Version: 1, Team: string(store.DefaultTeam), Pipeline: "memo-admission", Mode: runspec.IntakeExecute, Origin: runspec.OriginTrigger, Dispatch: runspec.DispatchHost,
				Git: runspec.Git{Repository: runspec.Repository{Key: "gh:1"}, SHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}, Source: runspec.Source{Location: runspec.SourceLocation{RemoteURL: "https://example.com/acme/repo.git", PipelineDir: ".sparkwing"}},
			}
			executor := func(f *storeHostFixture, invalid bool, body func(context.Context)) NodeHost {
				outputs := nativeStoreOutputRecords(t, t.Context(), f, request, objects)
				host, err := NewNodeExecutor(ExecutorDependencies{
					Store: f.State, Masker: f.Host.Masker, Validation: nodeproto.ValidationContext{Placement: nodeproto.PlacementLocal, Secrets: noV2Secrets{}},
					EnsureEngine: func(_ context.Context, identity engineid.Identity, target releaseasset.Target) (engine.Resolved, error) {
						return engine.Resolved{Identity: identity, Target: target}, nil
					},
					BindStorage: func(ctx context.Context, input NodeInput) (StorageBinding, error) {
						upload, err := outputs.Bind(ctx, input)
						return StorageBinding{Authority: upload.Authority, Records: outputs.Records, Bytes: &scriptedStorage{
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
						return &executorProcess{plan: plan, result: nodewire.RunResult{Outcome: "success", Output: json.RawMessage(`"cached"`)}, onRun: body, answer: memoAdmissionCallback}, nil
					},
				})
				if err != nil {
					t.Fatal(err)
				}
				return host
			}
			if tc.record != "" {
				warm := newStoreHostFixtureForRequest(t, db, plan, request)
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

			f := newStoreHostFixtureForRequest(t, db, plan, request)
			ref := runspec.NodeRef{RunID: runspec.RunID(f.Input.RunID), NodeID: "memo"}
			var requests atomic.Int32
			queued := make(chan struct{}, 1)
			admit := *machine
			admit.Daemon = admissionAcquireFunc(func(ctx context.Context, req wingwire.AdmissionRequest, notify func(wingwire.Queued)) (Lease, error) {
				requests.Add(1)
				return machine.Daemon.Acquire(ctx, req, notify)
			})
			admit.Queued = func(context.Context, runspec.NodeRef, wingwire.Queued) { queued <- struct{}{} }
			var bodies atomic.Int32
			host := executor(f, tc.record == "unverifiable", func(ctx context.Context) {
				bodies.Add(1)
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
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			done := make(chan error, 1)
			go func() { done <- execute(ctx) }()
			var err error
			var sawQueue bool
			select {
			case err = <-done:
			case <-queued:
				sawQueue = true
				state, queryErr := query(ctx)
				if queryErr != nil || len(state.Waiters) != 1 {
					t.Errorf("missing queued job: %+v, %v", state.Waiters, queryErr)
				}
				if tc.cancel {
					row, readErr := f.Tenant.ReadNode(ctx, ref)
					if readErr != nil || row.Status != runstate.StatusRunning || row.Attempt != 1 {
						t.Errorf("queued miss lacks a running attempt: %+v, %v", row, readErr)
					}
					_, cancelErr := f.Tenant.TransitionRun(ctx, runstate.RunTransition{RunID: ref.RunID, Actor: f.Control, To: runstate.RunCancelled, Cause: runstate.RunCancel})
					if cancelErr != nil {
						t.Error(cancelErr)
					}
					stop()
				} else if releaseErr := unsaturate(); releaseErr != nil {
					t.Error(releaseErr)
					stop()
				}
				err = <-done
			}

			want, wantBodies, wantRequests, wantHolders := runstate.NodeMemoized, int32(0), int32(0), 1
			if tc.record != "hit" {
				want, wantBodies, wantRequests, wantHolders = runstate.NodeSuccess, 1, 1, 0
			}
			if tc.cancel {
				want, wantBodies, wantHolders = runstate.NodeCancelled, 0, 1
				var cancelled *lease.CancelError
				if !errors.As(err, &cancelled) {
					t.Errorf("missing persisted cancellation: %v", err)
				}
			} else if err != nil {
				t.Error(err)
			}
			row, readErr := f.Tenant.ReadNode(t.Context(), ref)
			if readErr != nil || row.Outcome != want || row.Status != runstate.StatusDone || row.ClaimedBy != "" {
				t.Errorf("job did not settle as %s: %+v, %v", want, row, readErr)
			}
			state, queryErr := query(t.Context())
			if queryErr != nil || requests.Load() != wantRequests || bodies.Load() != wantBodies || len(state.Holders) != wantHolders || len(state.Waiters) != 0 || sawQueue != (wantRequests > 0) {
				t.Errorf("outcome=%s machine requests=%d, body calls=%d, holders=%+v, waiters=%+v, queued=%t, error=%v",
					row.Outcome, requests.Load(), bodies.Load(), state.Holders, state.Waiters, sawQueue, queryErr)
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

func TestMemoAdmissionSerializesCallbackSessions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		sessions := make(chan struct{}, 3)
		probeSlot := make(chan struct{}, 1)
		machine := newFakeDaemon()
		machine.hostGate = make(chan struct{})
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
			host.Admission.memoSessions = probeSlot
			finished := make(chan error, 1)
			done = append(done, finished)
			go func() { finished <- host.Execute(ctx, input) }()
		}
		synctest.Wait()
		if len(sessions) != 1 || len(machine.requests()) != 0 {
			t.Errorf("before first probe completes: sessions=%d machine requests=%d", len(sessions), len(machine.requests()))
		}
		close(release)
		synctest.Wait()
		if len(sessions) != 3 || len(machine.requests()) != 3 {
			t.Errorf("memo probes did not reach admission: sessions=%d machine requests=%d", len(sessions), len(machine.requests()))
		}
		cancel()
		for _, finished := range done {
			<-finished
		}
	})
}
