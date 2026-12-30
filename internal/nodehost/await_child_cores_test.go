package nodehost

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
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
			synctest.Test(t, func(t *testing.T) {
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
				logger := slog.New(slog.NewJSONHandler(&logs, nil))
				probes := 0
				var runLog []nodewire.FrameLog
				observe := awaitChildCores{
					log: func(ctx context.Context, frame nodewire.FrameLog) error {
						// safety: a write that never returns must still end; the bubble's clock advances only when it blocks.
						began := time.Now()
						<-ctx.Done()
						if took := time.Since(began); took != 250*time.Millisecond {
							t.Errorf("a stuck run log write held the parent for %v, want 250ms", took)
						}
						runLog = append(runLog, frame)
						return nil
					},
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
					if logs.Len() != 0 || len(runLog) != 0 {
						t.Fatalf("unexpected warning: %s, run log %+v", &logs, runLog)
					}
					return
				}
				if len(runLog) != 1 || runLog[0].Level != "warn" || !strings.Contains(runLog[0].Message, "Parent CPU reservation may be blocking AwaitChild on run child") {
					t.Fatalf("run log = %+v, want one warning", runLog)
				}
				got := logs.String()
				if strings.Count(got, "may be blocking") != 1 {
					t.Fatalf("wanted one warning across four polls, got %q", got)
				}
				for _, field := range []string{`"parent_run":"parent"`, `"parent_job":"await"`, `"child_run":"child"`, `"parent_held_cores":1,`, `"child_requested_cores":1,`, `"available_cores":0,`, "StartChild"} {
					if !strings.Contains(got, field) {
						t.Errorf("warning missing %q: %s", field, got)
					}
				}
			})
		})
	}
}

func TestAwaitChildWarnsWhenAChildCannotGetItsMemory(t *testing.T) {
	const gib = 1 << 30
	parent := string(wingwire.NodeHostParticipant("parent", "await"))
	other := wingwire.Holder{RunID: "other", ParticipantID: "other", Resources: wingwire.HostResources{Cores: 1}}
	for _, tc := range []struct {
		name       string
		parentHeld int64
		requested  int64
		others     []wingwire.Holder
		want       string
	}{
		{"the parent reserved the memory", 6 * gib, 4 * gib, []wingwire.Holder{other}, "Parent memory reservation may be blocking AwaitChild"},
		{"the parent is all that keeps the machine busy", 0, 8 * gib, nil, "Parent job may be blocking AwaitChild"},
		{"the machine cannot free it while others run too", 0, 8 * gib, []wingwire.Holder{other}, "Parent job may be blocking AwaitChild"},
		{"another job reserved the memory", 0, 8 * gib, []wingwire.Holder{{RunID: "other", ParticipantID: "other", Resources: wingwire.HostResources{Cores: 1, MemoryBytes: 6 * gib}}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			observe := awaitChildCores{
				parentRun: "parent", parentJob: "await", participant: parent,
				queue: func(context.Context) (wingwire.QueueState, error) {
					return wingwire.QueueState{
						Resources: []wingwire.ResourceState{{Key: "cores", Available: 4}, {Key: "memory", Available: 2 * gib}},
						Holders:   append([]wingwire.Holder{{RunID: "parent", ParticipantID: parent, Resources: wingwire.HostResources{Cores: 1, MemoryBytes: tc.parentHeld}}}, tc.others...),
						Waiters: []wingwire.Waiter{{
							RunID: "child", ParticipantID: string(wingwire.NodeHostParticipant("child", "body")),
							Resources: wingwire.HostResources{Cores: 1, MemoryBytes: tc.requested}, WaitingOn: []string{"memory"},
						}},
					}, nil
				},
				held: func(context.Context, uint64) bool { return true },
			}
			observe.check(t.Context(), slog.New(slog.NewJSONHandler(&logs, nil)), "child")
			got := logs.String()
			if tc.want == "" && got != "" || !strings.Contains(got, tc.want) {
				t.Fatalf("warning = %q, want %q", got, tc.want)
			}
			if tc.want != "" && !strings.Contains(got, `"available_memory_bytes":2147483648,`) {
				t.Errorf("warning %q lacks the free memory", got)
			}
		})
	}
}
