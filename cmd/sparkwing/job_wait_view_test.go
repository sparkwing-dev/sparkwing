package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
)

func waitingDetail(id string) controllerwire.RunDetail {
	run := listedRun(id, 1)
	run.Status, run.FinishedAt = "running", nil
	run.Jobs = []controllerwire.JobDetail{
		{ID: "done", Status: "done", Outcome: "success", Attempt: 1, WaitedMS: new((3 * time.Minute).Milliseconds())},
		{ID: "needs", Status: "pending", StatusDetail: "waiting for jobs it needs: job"},
		{ID: "newer", Status: "pending", StatusDetail: "waiting for approval", WaitingSince: new(time.Now().Add(-time.Minute))},
		{ID: "job", Status: "pending", StatusDetail: "ready, waiting to be claimed", WaitingSince: new(time.Now().Add(-time.Hour))},
		{ID: "newest", Status: "pending", StatusDetail: "waiting for approval", WaitingSince: new(time.Now().Add(-time.Second))},
	}
	return run
}

func TestRunStatusShowsWholeWaitsAndARunThatOnlyWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		run := waitingDetail("run")
		if err := writeRunDetail(&out, run, runStatusOptions{format: "pretty"}); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{
			"running, no job executing: job ready, waiting to be claimed (waited 1h0m0s so far)\n",
			"\twaited 3m0s to start\t", "\twaiting for jobs it needs: job\t", "\tready, waiting to be claimed (waited 1h0m0s so far)\t",
		} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("status misses %q:\n%s", want, &out)
			}
		}
		busy, finished := run, run
		busy.Jobs = append(busy.Jobs, controllerwire.JobDetail{ID: "busy", Status: "running", Attempt: 1})
		finished.FinishedAt = new(time.Now())
		for name, run := range map[string]controllerwire.RunDetail{"a run with an executing job": busy, "a finished run": finished} {
			out.Reset()
			if err := writeRunDetail(&out, run, runStatusOptions{format: "pretty"}); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out.String(), "no job executing") {
				t.Errorf("%s looks idle:\n%s", name, &out)
			}
		}
	})
}

func TestRunListShowsWhyARunningRunOnlyWaits(t *testing.T) {
	summary := waitingDetail("waiting")
	summary.Jobs = nil
	for _, test := range []struct {
		name, format string
		status       string
		wantReads    int
	}{{"waiting", "pretty", "running", 2}, {"waiting json", "json", "running", 2}, {"ids only", "plain", "running", 1}, {"nothing running", "pretty", "failed", 1}} {
		t.Run(test.name, func(t *testing.T) {
			reads := 0
			listed := summary
			listed.Status = test.status
			reader := listingReader{list: func(_ context.Context, q controllerwire.RunQuery) (controllerwire.RunPage, error) {
				reads++
				if q.View == controllerwire.RunViewSummary {
					return controllerwire.RunPage{Runs: []controllerwire.RunDetail{listed}, View: q.View}, nil
				}
				if q.Status != "running" || q.Limit != 1 {
					t.Errorf("detail read asked for %+v", q)
				}
				return controllerwire.RunPage{Runs: []controllerwire.RunDetail{waitingDetail("waiting")}}, nil
			}}
			var out bytes.Buffer
			if err := observeRunList(t.Context(), listingInvocation(t, "-o", test.format), reader, &out, &bytes.Buffer{}, nil); err != nil {
				t.Fatal(err)
			}
			if shown := strings.Contains(out.String(), "no job executing: job ready, waiting to be claimed"); reads != test.wantReads || shown != (test.wantReads == 2) {
				t.Fatalf("reads=%d, want %d:\n%s", reads, test.wantReads, &out)
			}
		})
	}
}

func TestAdmissionGrantCountsTheWholeWaitSinceReady(t *testing.T) {
	ready := time.Date(2026, 11, 14, 6, 0, 0, 0, time.UTC)
	event := func(kind, line string, after time.Duration) controllerwire.LogRecord {
		return controllerwire.LogRecord{RunID: "run", Event: kind, JobID: "job", LineNo: 1, Line: line, Time: new(ready.Add(after))}
	}
	grant := event("job_admission_granted", `{"wait_ms":30000}`, 63*time.Minute)
	for _, test := range []struct {
		name    string
		records []controllerwire.LogRecord
		want    string
	}{
		{"claimed again before it started", []controllerwire.LogRecord{event("job_ready", "null", 0), event("job_ready", "null", time.Minute), event("job_started", "null", 2*time.Minute), grant}, "job | admission granted 1h3m0s after the job was ready (30.0s in the machine queue)\n"},
		{"readiness not in view", []controllerwire.LogRecord{grant}, "job | admission granted after 30.0s in the machine queue\n"},
		{"resumed", []controllerwire.LogRecord{event("job_ready", "null", 0), event("job_admission_granted", "{}", time.Second), event("job_started", "null", time.Second), grant}, "job | admission granted after 30.0s in the machine queue\n"},
		{"lost its runner", []controllerwire.LogRecord{event("job_ready", "null", 0), event("job_started", "null", time.Second), event("job_ready", "null", 62*time.Minute), grant}, "job | admission granted 1m0s after the job was ready (30.0s in the machine queue)\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var out bytes.Buffer
			stream := &logStream{}
			for i, record := range test.records {
				if i == len(test.records)-1 {
					stream.admitted = []string{"job"}
				}
				if err := stream.write(&out, record); err != nil {
					t.Fatal(err)
				}
			}
			if out.String() != test.want {
				t.Fatalf("stream = %q, want %q", &out, test.want)
			}
		})
	}
}
