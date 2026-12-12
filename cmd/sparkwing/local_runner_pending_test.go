package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
)

type queueSlotReader struct {
	queueManagerFake
	waits []controllerwire.QueuedRunnerSlotWait
}

func (f *queueSlotReader) ReadQueueObservation(context.Context) (controllerwire.QueueObservation, error) {
	return controllerwire.QueueObservation{QueueState: f.queue, RunnerSlotWaits: f.waits}, nil
}

func TestRunnerSlotWaitInStatusAndQueueCommands(t *testing.T) {
	now := time.Now()
	var monitor pendingRunnerMonitor
	monitor.observe(now, wingd.RunnerSlots{Used: 4, Capacity: 4, Sampled: now}, map[string]time.Time{"r1": now})
	detail := controllerwire.RunDetail{ID: "r1", Status: "pending", RunnerSlotWait: monitor.status("r1")}
	for _, format := range []string{"plain", "pretty", "json"} {
		t.Run(format, func(t *testing.T) {
			var status, queue bytes.Buffer
			if err := observeRunStatus(t.Context(), statusInvocation(t, "-o", format, "--exit-zero"), &statusReader{details: []controllerwire.RunDetail{detail}}, &status, nil); exitCodeFor(err) != 3 {
				t.Fatalf("pending exit: %v", err)
			}
			manager := &queueSlotReader{waits: monitor.queue()}
			deps := queueDependencies{connect: func(context.Context, string) (controllerwire.QueueManager, func(), error) {
				return manager, func() {}, nil
			}}
			if err := runQueueCommandArgs(t.Context(), []string{"list", "-o", format}, &queue, deps); err != nil {
				t.Fatal(err)
			}
			want := "waiting for a runner slot (4/4 in use)"
			if format == "json" {
				want = `"used":4,"capacity":4`
			}
			if format == "plain" && !strings.Contains(queue.String(), "runner_slot_wait\tr1\t") {
				t.Errorf("missing plain runner wait record kind: %s", &queue)
			}
			if format == "pretty" && strings.Contains(queue.String(), "r1\twaiting") {
				t.Errorf("literal tab in pretty runner wait: %s", &queue)
			}
			for _, out := range []*bytes.Buffer{&status, &queue} {
				if !strings.Contains(out.String(), want) {
					t.Fatalf("missing %q in %s", want, out)
				}
				t.Log(out.String())
			}
		})
	}
}

func TestPendingRunnerWarningRate(t *testing.T) {
	var monitor pendingRunnerMonitor
	start := time.Unix(1000, 0)
	waits := map[string]time.Time{"r1": start, "r2": start.Add(time.Minute)}
	for _, tc := range []struct {
		elapsed time.Duration
		warn    bool
	}{
		{3*time.Minute - time.Second, false},
		{3 * time.Minute, true},
		{5 * time.Minute, false},
		{6 * time.Minute, true},
	} {
		oldest, warn := monitor.observe(start.Add(tc.elapsed), wingd.RunnerSlots{}, waits)
		if oldest != tc.elapsed || warn != tc.warn {
			t.Fatalf("at %s: oldest %s, warn %t", tc.elapsed, oldest, warn)
		}
	}
	if _, warn := monitor.observe(start.Add(12*time.Minute), wingd.RunnerSlots{}, nil); warn {
		t.Fatal("warned with no pending runs")
	}
}

func TestPendingRunnerWarningJournal(t *testing.T) {
	recorded := false
	reportPendingRunnerWait(2, wingd.RunnerSlots{Used: 4, Capacity: 4}, 3*time.Minute, func(kind string, data map[string]any) {
		if kind != "runner_claim_wait" || data["pending_runs"] != 2 || data["runner_slots"] != "4/4" || data["oldest_wait_ms"] != int64(180000) {
			t.Fatalf("warning journal %s: %v", kind, data)
		}
		recorded = true
		t.Logf("journal %s: %v", kind, data)
	})
	if !recorded {
		t.Fatal("missing runner claim wait journal record")
	}
}

func TestRunnerSlotWaitRejectsFutureSample(t *testing.T) {
	now := time.Now()
	var monitor pendingRunnerMonitor
	monitor.observe(now, wingd.RunnerSlots{Used: 1, Capacity: 1, Sampled: now.Add(time.Hour)}, map[string]time.Time{"r1": now})
	if monitor.status("r1") != nil || len(monitor.queue()) != 0 {
		t.Fatal("future sample produced a runner slot wait")
	}
}
