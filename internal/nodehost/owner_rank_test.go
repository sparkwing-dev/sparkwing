package nodehost

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func TestRemainingWorkRanksUnfinishedJobsByDownstreamChain(t *testing.T) {
	graph := store.ScheduleSnapshot{Nodes: []store.ScheduleNode{
		{ID: "fetch", Status: string(runstate.StatusDone)},
		{ID: "check"},
		{ID: "compile", Deps: []string{"fetch"}},
		{ID: "test", Deps: []string{"compile"}},
		{ID: "report", DepsIfPresent: []string{"test"}},
		{ID: "soak"},
	}}
	want := map[string]int64{"check": 1, "compile": 3, "test": 2, "report": 1, "soak": 1}
	if got := remainingWork(graph, jobDurations{}); !maps.Equal(got, want) {
		t.Fatalf("ranks by depth = %v, want %v", got, want)
	}
	measured := remainingWork(graph, durationWeights(means(map[string]int64{"check": 100, "test": 300, "report": 5, "soak": 9000})))
	want = map[string]int64{"check": 100, "compile": 505, "test": 305, "report": 5, "soak": 9000}
	if !maps.Equal(measured, want) {
		t.Fatalf("ranks by measured duration = %v, want %v", measured, want)
	}
}

func TestUnknownCostsStayComparableAfterMeasuredJobsFinish(t *testing.T) {
	durations := durationWeights(means(map[string]int64{"fetch": 1000}))
	graph := store.ScheduleSnapshot{Nodes: []store.ScheduleNode{
		{ID: "fetch"}, {ID: "lint"}, {ID: "build", Deps: []string{"fetch"}}, {ID: "test", Deps: []string{"build"}},
	}}
	waiting := remainingWork(graph, durations)["lint"]
	graph.Nodes[0].Status = string(runstate.StatusDone)
	ready := remainingWork(graph, durations)["build"]
	if waiting != 1000 || ready != 2000 {
		t.Fatalf("waiting lint rank = %d, newly ready build rank = %d", waiting, ready)
	}
}

func rankedOwner(t *testing.T) (*ownerFixture, *queueMachine, OwnerHost, RunInput, []string) {
	t.Helper()
	checks := jobIDs("check", 10)
	state, _, host, input := fanoutOwner(t, 0, append(slices.Clone(checks), "fetch")...)
	for id, needs := range map[string]string{"compile": "fetch", "test": "compile"} {
		state.snapshot.Nodes = append(state.snapshot.Nodes, runstate.NodeRow{Ref: runspec.NodeRef{RunID: "run", NodeID: runspec.NodeID(id)}, Spec: marshalEventFixture(t, nodewire.JobSpec{ID: id, Needs: []string{needs}}), Status: runstate.StatusPending, SpecHash: "job"})
	}
	// hack: the fixture projects jobs without their plan, so dependencies are read from the job declarations.
	project := host.Project
	host.Project = func(snapshot store.RunSnapshot) (store.ScheduleSnapshot, error) {
		graph, err := project(snapshot)
		for i, row := range snapshot.Nodes {
			var job nodewire.JobSpec
			if err := json.Unmarshal(row.Spec, &job); err != nil {
				return graph, err
			}
			graph.Nodes[i].Deps = job.Needs
		}
		return graph, err
	}
	machine := &queueMachine{capacity: 1}
	host.Local = func(row runstate.NodeRow) bool { return row.Ref.NodeID != "fetch" }
	host.executionAdmission = ComposeStartGate(state, &LocalAdmission{Hints: &JobHints{}, Daemon: machine}, true)
	return state, machine, host, input, checks
}

func TestOwnerClaimsALateCriticalJobAheadOfWaitingIndependentJobs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		state, machine, host, input, _ := rankedOwner(t)
		finish := make(chan struct{})
		host.Executor = blockingExecutor(state, finish, func(string) {})
		done := make(chan error, 1)
		go func() { _, err := host.Run(t.Context(), input); done <- err }()
		synctest.Wait()
		if got := claimCount(state); got != 2 {
			t.Fatalf("claimed %d jobs before any finished on a machine that admits 1", got)
		}
		state.finishElsewhere("fetch")
		synctest.Wait()
		for range 2 {
			finish <- struct{}{}
			synctest.Wait()
		}
		grants := machine.grants()
		if len(grants) != 3 || grants[2] != "run/compile" {
			t.Fatalf("machine admitted %v, want compile third: behind only the check running and the check already waiting for the machine", grants)
		}
		if compile, check := machine.requests["run/compile"].Rank, machine.requests[grants[0]].Rank; compile != 2 || check != 1 {
			t.Fatalf("machine admission was asked with rank %d for compile and %d for a check, want 2 and 1", compile, check)
		}
		close(finish)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		got := machine.grants()
		slices.Sort(got)
		if len(got) != 12 || len(slices.Compact(got)) != 12 {
			t.Fatalf("machine admitted %v, want each of the 12 local jobs once", got)
		}
	})
}

func TestOwnerRanksWithMeasuredDurations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		state, machine, host, input, checks := rankedOwner(t)
		durations := map[string]int64{"compile": 1000, "test": 1000, checks[7]: 60_000}
		for _, check := range checks {
			if check != checks[7] {
				durations[check] = 500
			}
		}
		host.executionAdmission.JobHistory = func(context.Context, string) (map[string]runstate.JobHistory, error) { return means(durations), nil }
		finish := make(chan struct{})
		host.Executor = blockingExecutor(state, finish, func(string) {})
		done := make(chan error, 1)
		go func() { _, err := host.Run(t.Context(), input); done <- err }()
		synctest.Wait()
		state.finishElsewhere("fetch")
		synctest.Wait()
		for range 3 {
			finish <- struct{}{}
			synctest.Wait()
		}
		grants := machine.grants()
		long, compile := slices.Index(grants, "run/"+checks[7]), slices.Index(grants, "run/compile")
		if long < 0 || long > 2 || compile < 0 || compile > 3 || machine.requests["run/"+checks[7]].Rank != 60_000 || machine.requests["run/compile"].Rank != 2000 {
			t.Fatalf("machine admitted %v from requests %+v, want the long check and compile behind at most the two checks that reached the machine before them", grants, machine.requests)
		}
		if sent := machine.requests["run/compile"]; sent.ExpectedP99MS != 1000 || sent.SampleCount != 1 {
			t.Fatalf("compile sent p99 %d over %d samples, want its measured 1000 over 1", sent.ExpectedP99MS, sent.SampleCount)
		}
		close(finish)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestOwnerFallsBackToDepthWhenHistoryIsUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name string
		read func(context.Context, string) (map[string]runstate.JobHistory, error)
	}{
		{"remote", nil},
		{"failed", func(context.Context, string) (map[string]runstate.JobHistory, error) {
			return means(map[string]int64{"compile": 7}), errors.New("unavailable")
		}},
		{"slow", func(ctx context.Context, _ string) (map[string]runstate.JobHistory, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				gate := StartGate{JobHistory: tc.read}
				start := time.Now()
				got := gate.jobHistory(t.Context(), "run")
				if got != nil || time.Since(start) > 500*time.Millisecond {
					t.Fatalf("history = %+v after %v", got, time.Since(start))
				}
			})
		})
	}
}

func TestJobHostAdmitsWithTheHintsItsRunHostRecorded(t *testing.T) {
	var got []wingwire.AdmissionRequest
	admission := &LocalAdmission{Hints: &JobHints{}, Daemon: admissionAcquireFunc(func(_ context.Context, request wingwire.AdmissionRequest, _ func(wingwire.Queued)) (Lease, error) {
		got = append(got, request)
		return nil, errors.New("stop after the request")
	})}
	accepted, row := localAdmissionSeal(t, localAdmissionOptions()), localAdmissionRow("job")
	admit := func() {
		hint, _ := admission.jobHint(row.Ref)
		_ = admission.machine(t.Context(), accepted, row, hint, false, func(context.Context) error { return nil })
	}
	admit()
	admission.hintJobs(accepted.RunID, runHints{
		ranks:   map[string]int64{"job": 42, "other": 7},
		history: map[string]runstate.JobHistory{"job": {MeanMS: 5, P99MS: 9, Samples: 3}, "other": {P99MS: 1, Samples: 1}},
	})
	admit()
	admission.forgetHints(accepted.RunID)
	admit()
	if len(got) != 3 {
		t.Fatalf("%d requests, want 3", len(got))
	}
	for i, want := range [][3]int64{{}, {42, 9, 3}, {}} {
		if sent := [3]int64{got[i].Rank, got[i].ExpectedP99MS, int64(got[i].SampleCount)}; sent != want {
			t.Errorf("request %d sent rank, p99 and samples %v, want %v", i, sent, want)
		}
	}
}

func means(durations map[string]int64) map[string]runstate.JobHistory {
	history := map[string]runstate.JobHistory{}
	for job, ms := range durations {
		history[job] = runstate.JobHistory{MeanMS: ms, P99MS: ms, Samples: 1}
	}
	return history
}
