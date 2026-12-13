package nodehost

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func TestAwaitChildCoreWarningUsesTheWaitingChildAndLiveParentLease(t *testing.T) {
	for _, tc := range []struct {
		name     string
		waitRun  string
		waiting  []string
		free     float64
		active   bool
		wantWarn bool
	}{
		{name: "child waiting for cores", waitRun: "child", waiting: []string{"cores"}, active: true, wantWarn: true},
		{name: "unrelated child", waitRun: "other", waiting: []string{"cores"}, active: true},
		{name: "spare capacity", waitRun: "child", free: 1, active: true},
		{name: "memory wait", waitRun: "child", waiting: []string{"memory"}, active: true},
		{name: "released parent lease", waitRun: "child", waiting: []string{"cores"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent := string(wingwire.NodeHostParticipant("parent", "await"))
			snapshot := wingwire.QueueState{
				AdmissionRevision: 7,
				Resources:         []wingwire.ResourceState{{Key: "cores", Capacity: 1 + tc.free, Held: 1, Available: tc.free}},
				Holders:           []wingwire.Holder{{RunID: "parent", ParticipantID: parent, Resources: wingwire.HostResources{Cores: 1}}},
				Waiters: []wingwire.Waiter{{
					RunID: tc.waitRun, ParticipantID: string(wingwire.NodeHostParticipant(tc.waitRun, "body")),
					Resources: wingwire.HostResources{Cores: 1}, WaitingOn: tc.waiting,
				}},
			}
			var logs bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&logs, nil))
			probes := 0
			observe := awaitChildCores{
				parentRun: "parent", parentJob: "await", participant: parent,
				queue: func(context.Context) (wingwire.QueueState, error) {
					probes++
					return snapshot, nil
				},
				held: func(_ context.Context, revision uint64) bool {
					return tc.active && revision == 7
				},
			}
			for range 4 {
				observe.check(t.Context(), logger, "child")
			}
			if probes > 1 {
				t.Fatalf("successive polls made %d queue reads", probes)
			}
			if !tc.wantWarn {
				if logs.Len() != 0 {
					t.Fatalf("unexpected warning: %s", &logs)
				}
				return
			}
			got := logs.String()
			if strings.Count(got, "may be blocking") != 1 {
				t.Fatalf("wanted one warning across four polls, got %q", got)
			}
			for _, field := range []string{"parent_run=parent", "parent_job=await", "child_run=child", "parent_held_cores=1", "child_requested_cores=1", "available_cores=0", "StartChild"} {
				if !strings.Contains(got, field) {
					t.Errorf("warning missing %q: %s", field, got)
				}
			}
		})
	}
}
