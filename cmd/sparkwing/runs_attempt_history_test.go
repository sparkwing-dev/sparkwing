package main

import (
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
)

func attemptHistorySection(t *testing.T, detail controllerwire.RunDetail, job string) string {
	t.Helper()
	var out strings.Builder
	if err := writeRunDetail(&out, detail, runStatusOptions{format: "pretty"}); err != nil {
		t.Fatal(err)
	}
	_, section, found := strings.Cut(out.String(), job+" attempts:\n")
	if !found {
		return ""
	}
	var lines []string
	for line := range strings.Lines(section) {
		if !strings.HasPrefix(line, "  ") {
			break
		}
		lines = append(lines, strings.TrimSpace(line))
	}
	return strings.Join(lines, "\n")
}

func inOrder(text string, phrases ...string) bool {
	for _, phrase := range phrases {
		_, rest, found := strings.Cut(text, phrase)
		if !found {
			return false
		}
		text = rest
	}
	return true
}

func finishedAttempt(job string, attempt, generation int64, outcome, reason string) controllerwire.AttemptDetail {
	at := time.Unix(attempt, 0).UTC()
	return controllerwire.AttemptDetail{JobID: job, Attempt: attempt, Generation: generation, Outcome: outcome, Reason: reason, StartedAt: &at, FinishedAt: &at}
}

func TestRunStatusExplainsRunnerLossThenApplicationRetryThenStop(t *testing.T) {
	detail := controllerwire.RunDetail{
		ID: "run", Status: "failed",
		Jobs: []controllerwire.JobDetail{{ID: "test-api", Status: "done", Outcome: "failed", Attempt: 3, Generation: 2}, {ID: "publish", Status: "done", Outcome: "cancelled"}},
		Attempts: []controllerwire.AttemptDetail{
			finishedAttempt("test-api", 3, 2, "failed", ""),
			finishedAttempt("test-api", 1, 1, "failed", "agent_lost"),
			finishedAttempt("test-api", 2, 2, "failed", "timeout"),
		},
	}
	got := attemptHistorySection(t, detail, "test-api")
	if !inOrder(got,
		"attempt 1: failed (agent_lost)", "whether the job's code finished is unknown",
		"then: requeued on a new claim after runner loss 1.",
		"attempt 2: failed (timeout).",
		"then: retried on the same claim under the job's retry policy, application retry 1.",
		"attempt 3: failed.",
		"then: stopped after 1 application retry.", "does not record the job's retry limit",
	) {
		t.Fatalf("attempt history:\n%s", got)
	}
}

func TestRunStatusExplainsStopsForRunnerLossLimitAndCancellation(t *testing.T) {
	limitReached, later := time.Unix(3, 0).UTC(), time.Unix(9, 0).UTC()
	detail := controllerwire.RunDetail{
		ID: "run", Status: "failed",
		Jobs: []controllerwire.JobDetail{
			{ID: "lost", Status: "done", Outcome: "failed", FinishedAt: &limitReached},
			{ID: "cancelled", Status: "done", Outcome: "cancelled"},
			{ID: "requeued", Status: "pending"},
			{ID: "unclaimed", Status: "done", Outcome: "failed", Reason: "queue_timeout", FinishedAt: &later},
		},
		Attempts: []controllerwire.AttemptDetail{
			finishedAttempt("lost", 1, 1, "failed", "agent_lost"),
			finishedAttempt("lost", 2, 3, "failed", "agent_lost"),
			finishedAttempt("lost", 3, 4, "failed", "agent_lost"),
			finishedAttempt("cancelled", 1, 1, "failed", "oom_killed"),
			finishedAttempt("cancelled", 2, 1, "cancelled", "cancel_requested"),
			finishedAttempt("requeued", 1, 1, "failed", "agent_lost"),
			finishedAttempt("unclaimed", 1, 1, "failed", "agent_lost"),
		},
	}
	lost := attemptHistorySection(t, detail, "lost")
	if !strings.Contains(lost, "then: requeued on a new claim after runner loss 2.") || !strings.HasSuffix(lost, "then: stopped after runner loss 3, the limit for requeueing after runner loss.") {
		t.Fatalf("runner loss limit:\n%s", lost)
	}
	cancelled := attemptHistorySection(t, detail, "cancelled")
	if !strings.Contains(cancelled, "attempt 1: failed (oom_killed).") || !strings.HasSuffix(cancelled, "attempt 2: cancelled (cancel_requested).\nthen: stopped because the job was cancelled.") {
		t.Fatalf("cancellation:\n%s", cancelled)
	}
	requeued := attemptHistorySection(t, detail, "requeued")
	if !strings.HasSuffix(requeued, "then: requeued after runner loss 1. No later attempt has started.") {
		t.Fatalf("pending requeue:\n%s", requeued)
	}
	if unclaimed := attemptHistorySection(t, detail, "unclaimed"); !strings.HasSuffix(unclaimed, "then: requeued after runner loss 1. No later attempt has started.") {
		t.Fatalf("failure after requeue:\n%s", unclaimed)
	}
}

func TestRunStatusOmitsAttemptHistoryForSingleOrdinaryAttempt(t *testing.T) {
	running := time.Unix(1, 0).UTC()
	detail := controllerwire.RunDetail{
		ID: "run", Status: "failed",
		Jobs: []controllerwire.JobDetail{{ID: "build", Status: "done", Outcome: "failed"}, {ID: "deploy", Status: "running"}},
		Attempts: []controllerwire.AttemptDetail{
			finishedAttempt("build", 1, 1, "failed", "sdk_error"),
			{JobID: "deploy", Attempt: 1, Generation: 1, StartedAt: &running},
		},
	}
	for _, job := range []string{"build", "deploy"} {
		if got := attemptHistorySection(t, detail, job); got != "" {
			t.Fatalf("%s should have no attempt history:\n%s", job, got)
		}
	}
}

func TestRunStatusDescribesNewClaimWithoutRunnerLossAsUnexplained(t *testing.T) {
	running := time.Unix(3, 0).UTC()
	detail := controllerwire.RunDetail{
		ID: "run", Status: "running",
		Jobs: []controllerwire.JobDetail{{ID: "resumed", Status: "running"}},
		Attempts: []controllerwire.AttemptDetail{
			finishedAttempt("resumed", 1, 1, "failed", ""),
			{JobID: "resumed", Attempt: 2, Generation: 2, StartedAt: &running},
		},
	}
	got := attemptHistorySection(t, detail, "resumed")
	if got != "attempt 1: failed.\nthen: started again on a new claim.\nattempt 2: running." {
		t.Fatalf("attempt history:\n%s", got)
	}
}
