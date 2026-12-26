package nodehost

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"testing"
	"testing/synctest"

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
	if got := remainingWork(graph); !maps.Equal(got, want) {
		t.Fatalf("ranks by depth = %v, want %v", got, want)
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
	host.executionAdmission = ComposeStartGate(state, &LocalAdmission{Ranks: &JobRanks{}, Daemon: machine}, true)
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
		if compile, check := machine.ranks["run/compile"], machine.ranks[grants[0]]; compile != 2 || check != 1 {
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

func TestJobHostAdmitsWithTheRankItsRunHostRecorded(t *testing.T) {
	var got []int64
	admission := &LocalAdmission{Ranks: &JobRanks{}, Daemon: admissionAcquireFunc(func(_ context.Context, request wingwire.AdmissionRequest, _ func(wingwire.Queued)) (Lease, error) {
		got = append(got, request.Rank)
		return nil, errors.New("stop after the request")
	})}
	accepted, row := localAdmissionSeal(t, localAdmissionOptions()), localAdmissionRow("job")
	admit := func() { _ = admission.node(t.Context(), accepted, row, func(context.Context) error { return nil }) }
	admit()
	admission.rankJobs(accepted.RunID, map[string]int64{"job": 42, "other": 7})
	admit()
	admission.forgetRanks(accepted.RunID)
	admit()
	if len(got) != 3 || got[0] != 0 || got[1] != 42 || got[2] != 0 {
		t.Fatalf("ranks sent = %v, want [0 42 0]", got)
	}
}
