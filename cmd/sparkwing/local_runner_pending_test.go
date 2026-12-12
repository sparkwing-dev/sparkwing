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
	monitor.observe(wingd.RunnerSlots{Used: 4, Capacity: 4, Sampled: now}, map[string]time.Time{"r1": now})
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
			for _, out := range []*bytes.Buffer{&status, &queue} {
				if !strings.Contains(out.String(), want) {
					t.Fatalf("missing %q in %s", want, out)
				}
				t.Log(out.String())
			}
		})
	}
}
