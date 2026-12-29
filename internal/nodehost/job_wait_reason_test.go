package nodehost

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controller"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

type waitFixture struct {
	*storeHostFixture
	clock *time.Time
}

type shownJob struct {
	Status       string     `json:"status"`
	StatusDetail string     `json:"status_detail"`
	WaitingSince *time.Time `json:"waiting_since"`
	WaitedMS     *int64     `json:"waited_ms"`
}

func newWaitFixture(t *testing.T, workers int, jobs ...nodewire.JobSpec) waitFixture {
	t.Helper()
	return newWaitFixtureOn(t, openStore, workers, jobs...)
}

func newWaitFixtureOn(t *testing.T, open func(*testing.T, ...store.Option) *store.Store, workers int, jobs ...nodewire.JobSpec) waitFixture {
	t.Helper()
	clock := new(time.Now().UTC())
	database := open(t, teststore.WithClock(func() time.Time { return *clock }))
	f := waitFixture{newWaitRun(t, database, workers, jobs...), clock}
	f.sql(t, `UPDATE triggers SET lease_expires_at=?`, clock.Add(time.Hour).UnixNano())
	return f
}

func newWaitRun(t *testing.T, database *store.Store, workers int, jobs ...nodewire.JobSpec) *storeHostFixture {
	t.Helper()
	request := runspec.Request{Version: 1, Team: string(store.DefaultTeam), Pipeline: "p", Mode: runspec.IntakeExecute, Origin: runspec.OriginTrigger, Dispatch: runspec.DispatchHost, Git: runspec.Git{Repository: runspec.Repository{Key: "gh:1"}}}
	if workers > 0 {
		request.Options.Workers = runspec.Setting[int]{Optional: runspec.Optional[int]{Set: true, Value: workers}}
	}
	return newStoreHostFixtureForEngine(t, database, nodewire.PlanDoc{Jobs: jobs}, request, engineid.Identity{Version: "v1.0.0", ManifestDigest: "manifest", Pin: engineid.Pin{SDK: engineid.GoSDK, Version: "v1.0.0", Replacement: "/engine"}})
}

func (f waitFixture) shown(t *testing.T) map[string]shownJob {
	t.Helper()
	reads := controller.NewEngineController(f.Store, controller.EngineController{})
	detail, err := reads.RunDetail(t.Context(), capability.Authorized{Target: capability.Target{Team: string(store.DefaultTeam), RunID: f.Input.RunID}})
	if err != nil {
		t.Fatal(err)
	}
	jobs := map[string]shownJob{}
	for _, job := range detail.Jobs {
		body, err := json.Marshal(job)
		if err != nil {
			t.Fatal(err)
		}
		var shown shownJob
		if err := json.Unmarshal(body, &shown); err != nil {
			t.Fatal(err)
		}
		jobs[job.ID] = shown
	}
	return jobs
}

func (f waitFixture) sql(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := teststore.Exec(t.Context(), f.Store, query, args...); err != nil {
		t.Fatal(err)
	}
}

func (f waitFixture) ref(job string) runspec.NodeRef {
	return runspec.NodeRef{RunID: runspec.RunID(f.Input.RunID), NodeID: runspec.NodeID(job)}
}

func (f waitFixture) start(t *testing.T, job string) (NodeInput, runstate.Actor) {
	t.Helper()
	_, input := claimRemote(t, f.storeHostFixture, job)
	return input, f.begin(t, &input)
}

func (f waitFixture) begin(t *testing.T, input *NodeInput) runstate.Actor {
	t.Helper()
	actor := executorActor(*input)
	permit, err := f.Tenant.MayStart(t.Context(), waitBinding(*input), actor)
	if err != nil || permit.Kind != runstate.AcquireGranted {
		t.Fatalf("permit = %+v, %v", permit, err)
	}
	applied, err := f.Tenant.TransitionNode(t.Context(), store.StartNode{Ref: f.ref(input.NodeID), Actor: actor, SourceAttempt: new(input.Attempt)})
	if err != nil {
		t.Fatal(err)
	}
	input.Attempt = applied.Attempt
	return actor
}

func waitBinding(input NodeInput) runstate.CapacityBinding {
	return runstate.CapacityBinding{RunID: input.Accepted.RunID, NodeID: input.NodeID, Generation: int64(input.Generation)}
}

func waitJob(id string, needs ...string) nodewire.JobSpec {
	return nodewire.JobSpec{ID: id, Needs: needs, Steps: []nodewire.StepSpec{{ID: "body"}}}
}

func TestEveryUnstartedJobShowsOneReasonAndItsWholeWait(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { checkEveryUnstartedJob(t, openStore) })
	t.Run("postgres", func(t *testing.T) {
		checkEveryUnstartedJob(t, func(t *testing.T, opts ...store.Option) *store.Store {
			return teststore.OpenPostgresSchema(t, append([]store.Option{withHostPolicies()}, opts...)...)
		})
	})
}

func checkEveryUnstartedJob(t *testing.T, open func(*testing.T, ...store.Option) *store.Store) {
	t.Helper()
	const waited = 7 * time.Minute
	grouped := func(id string) nodewire.JobSpec { return capacityPlan("queue", 0, id).Jobs[0] }
	for _, test := range []struct {
		name                       string
		jobs                       []nodewire.JobSpec
		workers                    int
		arrange                    func(*testing.T, waitFixture)
		want                       string
		cause                      runstate.WaitCause
		notReady, resumed, started bool
	}{
		{name: "unfinished dependency", jobs: []nodewire.JobSpec{waitJob("build"), waitJob("job", "build")}, arrange: func(t *testing.T, f waitFixture) {
			releaseRemote(t, f.storeHostFixture, "build")
		}, want: "waiting for jobs it needs: build", cause: runstate.WaitDependencies, notReady: true},
		{name: "not released by its run", jobs: []nodewire.JobSpec{waitJob("job")}, arrange: func(*testing.T, waitFixture) {}, want: "waiting for the run to release it", cause: runstate.WaitRelease, notReady: true},
		{name: "approval", jobs: []nodewire.JobSpec{{ID: "job", Approval: &nodewire.ApprovalSpec{Message: "ship?"}}}, arrange: func(t *testing.T, f waitFixture) {
			if _, err := f.Tenant.TransitionNode(t.Context(), store.OpenApprovalNode{Ref: f.ref("job"), Actor: f.Actor}); err != nil {
				t.Fatal(err)
			}
		}, want: "waiting for approval", cause: runstate.WaitApproval},
		{name: "ready and unclaimed", jobs: []nodewire.JobSpec{waitJob("job")}, arrange: func(t *testing.T, f waitFixture) {
			releaseRemote(t, f.storeHostFixture, "job")
		}, want: "ready, waiting to be claimed", cause: runstate.WaitClaim},
		{name: "scheduled for later", jobs: []nodewire.JobSpec{waitJob("job")}, arrange: func(t *testing.T, f waitFixture) {
			releaseRemote(t, f.storeHostFixture, "job")
			f.sql(t, `UPDATE nodes SET ready_at=?`, f.clock.Add(time.Hour).UnixNano())
		}, want: "waiting for its scheduled start at ", cause: runstate.WaitScheduledStart},
		{name: "run without an owner", jobs: []nodewire.JobSpec{waitJob("job")}, arrange: func(t *testing.T, f waitFixture) {
			releaseRemote(t, f.storeHostFixture, "job")
			f.sql(t, `UPDATE triggers SET status='pending',claimed_by=NULL,capability_prefix='',claimed_at=NULL,lease_expires_at=NULL`)
		}, want: "waiting for a runner to pick up this run", cause: runstate.WaitRunOwner},
		{name: "ineligible host", jobs: []nodewire.JobSpec{{ID: "job", Steps: []nodewire.StepSpec{{ID: "body"}}, Requires: []string{"gpu"}}}, arrange: func(t *testing.T, f waitFixture) {
			releaseRemote(t, f.storeHostFixture, "job")
		}, want: "waiting: requires runner labels gpu", cause: runstate.WaitPlacement},
		{name: "no eligible runner", jobs: []nodewire.JobSpec{waitJob("job")}, arrange: func(t *testing.T, f waitFixture) {
			releaseRemote(t, f.storeHostFixture, "job")
			f.sql(t, `UPDATE nodes SET attention_reason='node job needs gpu; no agent in team default has it'`)
		}, want: "node job needs gpu; no agent in team default has it", cause: runstate.WaitPlacement},
		{name: "full group before its claim", jobs: []nodewire.JobSpec{grouped("holder"), grouped("job")}, arrange: func(t *testing.T, f waitFixture) {
			releaseRemote(t, f.storeHostFixture, "holder")
			releaseRemote(t, f.storeHostFixture, "job")
			f.start(t, "holder")
		}, want: "waiting for concurrency group capacity (global scope)", cause: runstate.WaitConcurrencyGroup},
		{name: "full group after its claim", jobs: []nodewire.JobSpec{grouped("holder"), grouped("job")}, arrange: func(t *testing.T, f waitFixture) {
			releaseRemote(t, f.storeHostFixture, "holder")
			releaseRemote(t, f.storeHostFixture, "job")
			_, holder := claimRemote(t, f.storeHostFixture, "holder")
			_, job := claimRemote(t, f.storeHostFixture, "job")
			f.begin(t, &holder)
			if permit, err := f.Tenant.MayStart(t.Context(), waitBinding(job), executorActor(job)); err != nil || permit.Kind != runstate.AcquireQueued {
				t.Fatalf("permit = %+v, %v", permit, err)
			}
		}, want: "waiting for concurrency group capacity (global scope)", cause: runstate.WaitConcurrencyGroup},
		{name: "claimed without a queue record", jobs: []nodewire.JobSpec{waitJob("job")}, arrange: func(t *testing.T, f waitFixture) {
			releaseRemote(t, f.storeHostFixture, "job")
			claimRemote(t, f.storeHostFixture, "job")
		}, want: "unknown: a runner claimed this job", cause: runstate.WaitUnknown},
		{name: "queue record missing", jobs: []nodewire.JobSpec{waitJob("job")}, arrange: func(t *testing.T, f waitFixture) {
			releaseRemote(t, f.storeHostFixture, "job")
			claimRemote(t, f.storeHostFixture, "job")
			f.event(t, runstate.EventAdmissionQueued)
			f.sql(t, `DELETE FROM events WHERE kind='job_admission_queued'`)
		}, want: "unknown: a runner claimed this job", cause: runstate.WaitUnknown},
		{name: "second claim's record missing after a queued first claim", jobs: []nodewire.JobSpec{waitJob("job")}, arrange: func(t *testing.T, f waitFixture) {
			releaseRemote(t, f.storeHostFixture, "job")
			_, input := claimRemote(t, f.storeHostFixture, "job")
			f.event(t, runstate.EventAdmissionQueued)
			if err := f.Tenant.RelinquishStart(t.Context(), waitBinding(input), executorActor(input)); err != nil {
				t.Fatal(err)
			}
			claimRemote(t, f.storeHostFixture, "job")
			f.sql(t, `DELETE FROM events WHERE seq=(SELECT MAX(seq) FROM events WHERE kind='job_claimed')`)
		}, want: "unknown: a runner claimed this job", cause: runstate.WaitUnknown},
		{name: "admitted and not started", jobs: []nodewire.JobSpec{waitJob("job")}, arrange: func(t *testing.T, f waitFixture) {
			releaseRemote(t, f.storeHostFixture, "job")
			claimRemote(t, f.storeHostFixture, "job")
			f.event(t, runstate.EventAdmissionQueued)
			*f.clock = f.clock.Add(time.Second)
			f.event(t, runstate.EventAdmissionGranted)
		}, want: "admitted by its machine, waiting to start", cause: runstate.WaitStart},
		{name: "machine capacity", jobs: []nodewire.JobSpec{waitJob("job")}, arrange: func(t *testing.T, f waitFixture) {
			releaseRemote(t, f.storeHostFixture, "job")
			claimRemote(t, f.storeHostFixture, "job")
			f.event(t, runstate.EventAdmissionQueued)
		}, want: "waiting for local CPU admission: needs 2 cores, 1 available", cause: runstate.WaitMachineCapacity},
		{name: "machine capacity during an early check", jobs: []nodewire.JobSpec{waitJob("job")}, arrange: func(t *testing.T, f waitFixture) {
			releaseRemote(t, f.storeHostFixture, "job")
			f.start(t, "job")
			*f.clock = f.clock.Add(time.Second)
			f.event(t, runstate.EventAdmissionQueued)
		}, want: "waiting for local CPU admission: needs 2 cores, 1 available", cause: runstate.WaitMachineCapacity},
		{name: "cancellation", jobs: []nodewire.JobSpec{waitJob("job")}, arrange: func(t *testing.T, f waitFixture) {
			releaseRemote(t, f.storeHostFixture, "job")
			f.sql(t, `UPDATE runs SET cancel_requested_at=?`, f.clock.UnixNano())
		}, want: "waiting to be cancelled", cause: runstate.WaitCancellation},
		{name: "paused by a person", jobs: []nodewire.JobSpec{waitJob("job")}, arrange: func(t *testing.T, f waitFixture) {
			releaseRemote(t, f.storeHostFixture, "job")
			f.sql(t, `UPDATE nodes SET status_detail='paused'`)
		}, want: "paused", cause: runstate.WaitPaused},
		{name: "retry backoff", jobs: []nodewire.JobSpec{{ID: "job", Steps: []nodewire.StepSpec{{ID: "body"}}, Retry: &nodewire.RetrySpec{Attempts: 1, BackoffMS: new((5 * time.Minute).Milliseconds())}}}, arrange: func(t *testing.T, f waitFixture) {
			releaseRemote(t, f.storeHostFixture, "job")
			input, actor := f.start(t, "job")
			*f.clock = f.clock.Add(time.Second)
			if _, err := f.Tenant.TransitionNode(t.Context(), store.RetryNode{Ref: f.ref("job"), Actor: actor, SourceAttempt: &input.Attempt, RetryAt: new(f.clock.Add(5 * time.Minute)), Result: &runstate.NodeResult{Outcome: runstate.NodeFailed}}); err != nil {
				t.Fatal(err)
			}
			*f.clock = f.clock.Add(-waited)
		}, want: "waiting to retry at ", cause: runstate.WaitRetryBackoff, resumed: true},
		{name: "awaited child", jobs: []nodewire.JobSpec{waitJob("job")}, arrange: func(t *testing.T, f waitFixture) {
			releaseRemote(t, f.storeHostFixture, "job")
			f.start(t, "job")
			*f.clock = f.clock.Add(time.Second)
			child := newWaitRun(t, f.Store, 0, waitJob("child"))
			f.sql(t, `UPDATE runs SET parent_run_id=?,parent_node_id='job' WHERE id=?`, f.Input.RunID, child.Input.RunID)
		}, want: "waiting for child run ", cause: runstate.WaitChildRun, resumed: true},
		{name: "running", jobs: []nodewire.JobSpec{waitJob("job")}, arrange: func(t *testing.T, f waitFixture) {
			releaseRemote(t, f.storeHostFixture, "job")
			*f.clock = f.clock.Add(time.Minute)
			f.start(t, "job")
		}, started: true},
		{name: "running after its early check was admitted", jobs: []nodewire.JobSpec{waitJob("job")}, arrange: func(t *testing.T, f waitFixture) {
			releaseRemote(t, f.storeHostFixture, "job")
			f.start(t, "job")
			f.event(t, runstate.EventAdmissionQueued)
			*f.clock = f.clock.Add(time.Minute)
			f.event(t, runstate.EventAdmissionGranted)
		}, started: true},
		{name: "done", jobs: []nodewire.JobSpec{waitJob("job")}, arrange: func(t *testing.T, f waitFixture) {
			releaseRemote(t, f.storeHostFixture, "job")
			*f.clock = f.clock.Add(time.Minute)
			_, input := claimRemote(t, f.storeHostFixture, "job")
			if err := f.report(t.Context(), input, runstate.NodeSuccess); err != nil {
				t.Fatal(err)
			}
		}, started: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newWaitFixtureOn(t, open, test.workers, test.jobs...)
			ready := *f.clock
			test.arrange(t, f)
			arranged := *f.clock
			*f.clock = f.clock.Add(waited)
			f.sql(t, `UPDATE concurrency_holders SET lease_expires_at=?`, f.clock.Add(time.Hour).UnixNano())
			view, err := f.Tenant.ReadRunView(t.Context(), f.Input.RunID)
			if err != nil {
				t.Fatal(err)
			}
			for _, node := range view.Snapshot.Nodes {
				if node.Ref.NodeID == "job" && node.WaitCause != test.cause {
					t.Errorf("wait cause %q, want %q", node.WaitCause, test.cause)
				}
			}
			job := f.shown(t)["job"]
			if test.want == "" && job.StatusDetail != "" || !strings.Contains(job.StatusDetail, test.want) || strings.Contains(job.StatusDetail, "\n") {
				t.Errorf("status=%s status_detail=%q, want %q", job.Status, job.StatusDetail, test.want)
			}
			switch {
			case test.started:
				if job.WaitingSince != nil || job.WaitedMS == nil || *job.WaitedMS != time.Minute.Milliseconds() {
					t.Errorf("started job: waiting_since=%v waited_ms=%s, want 1m0s from ready to start", job.WaitingSince, shownWait(job))
				}
			case test.notReady:
				if job.WaitingSince != nil || job.WaitedMS != nil {
					t.Errorf("unready job reports a wait: waiting_since=%v waited_ms=%s", job.WaitingSince, shownWait(job))
				}
			case test.resumed:
				if job.WaitingSince == nil || !job.WaitingSince.After(ready) || job.WaitedMS == nil {
					t.Errorf("paused job: waiting_since=%v waited_ms=%s", job.WaitingSince, shownWait(job))
				}
			default:
				if job.WaitingSince == nil || !job.WaitingSince.Equal(ready) || job.WaitedMS != nil {
					t.Errorf("waiting_since=%v waited_ms=%s, want its ready time %v (arranged at %v)", job.WaitingSince, shownWait(job), ready, arranged)
				}
			}
		})
	}
}

func shownWait(job shownJob) string {
	if job.WaitedMS == nil {
		return "none"
	}
	return (time.Duration(*job.WaitedMS) * time.Millisecond).String()
}

func (f waitFixture) event(t *testing.T, kind string) {
	t.Helper()
	if err := f.Tenant.AppendEvent(t.Context(), f.Input.RunID, "job", kind, []byte(`{"blocking_reason":"needs 2 cores, 1 available","position":2}`)); err != nil {
		t.Fatal(err)
	}
}

func TestJobsBehindTheirRunsClaimCapSayWhatTheyWaitBehind(t *testing.T) {
	for _, test := range []struct {
		name             string
		workers, claimed int
		machine          bool
	}{
		{name: "machine width", workers: 16, claimed: 4, machine: true},
		{name: "--workers", workers: 2, claimed: 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			var jobs []nodewire.JobSpec
			for _, id := range jobIDs("job", 12) {
				jobs = append(jobs, waitJob(id))
			}
			f := newWaitFixture(t, test.workers, jobs...)
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if test.machine {
					f.Host.executionAdmission = ComposeStartGate(f.Tenant, &LocalAdmission{Daemon: &queueMachine{capacity: 2}}, true)
				}
				f.Host.Executor = blockingExecutor(nil, make(chan struct{}), func(string) {})
				done := make(chan error, 1)
				go func() { _, err := f.Host.Run(ctx, f.Input); done <- err }()
				synctest.Wait()
				behind, claimed := 0, 0
				for id, job := range f.shown(t) {
					if capacityRow(t, f.storeHostFixture, id).ClaimedBy != "" {
						claimed++
						if job.StatusDetail == "" || job.WaitingSince == nil {
							t.Errorf("claimed %s: status=%s status_detail=%q waiting_since=%v", id, job.Status, job.StatusDetail, job.WaitingSince)
						}
						continue
					}
					behind++
					if !strings.Contains(job.StatusDetail, "waiting behind other jobs of this run") || job.WaitingSince == nil {
						t.Errorf("unclaimed %s: status=%s status_detail=%q waiting_since=%v", id, job.Status, job.StatusDetail, job.WaitingSince)
					}
				}
				if claimed != test.claimed || behind != len(jobs)-test.claimed {
					t.Errorf("claimed=%d behind=%d, want %d claimed", claimed, behind, test.claimed)
				}
				cancel()
				<-done
			})
		})
	}
}
