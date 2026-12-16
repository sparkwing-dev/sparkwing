package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/opsview"
)

func attemptHistorySection(t *testing.T, detail controllerwire.RunDetail, view, job string) string {
	t.Helper()
	var out strings.Builder
	if err := writeRunDetail(&out, detail, runStatusOptions{format: "pretty", view: view}); err != nil {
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

func finishedAttempt(job string, attempt, generation int64, outcome, reason string) controllerwire.AttemptDetail {
	at := time.Unix(attempt, 0).UTC()
	return controllerwire.AttemptDetail{JobID: job, Attempt: attempt, Generation: generation, Outcome: outcome, Reason: reason, StartedAt: &at, FinishedAt: &at}
}

func doneJob(id, outcome, reason string, attempt, generation int64) controllerwire.JobDetail {
	at := time.Unix(attempt, 0).UTC()
	return controllerwire.JobDetail{ID: id, Status: "done", Outcome: outcome, Reason: reason, Attempt: attempt, Generation: generation, FinishedAt: &at}
}

func runWith(jobs []controllerwire.JobDetail, attempts ...controllerwire.AttemptDetail) controllerwire.RunDetail {
	return controllerwire.RunDetail{ID: "run", Status: "failed", Jobs: jobs, Attempts: attempts}
}

func noInferredCause(t *testing.T, got string) {
	t.Helper()
	for _, claim := range []string{"runner", "limit", "unknown", "requeue", "No later attempt"} {
		if strings.Contains(got, claim) {
			t.Fatalf("history infers %q:\n%s", claim, got)
		}
	}
}

func TestRunStatusShowsRecordedAttemptsWithSameClaimRetriesAndNewClaims(t *testing.T) {
	for _, view := range []string{"summary", "timeline"} {
		t.Run(view, func(t *testing.T) {
			detail := runWith([]controllerwire.JobDetail{doneJob("test-api", "failed", "", 3, 2)},
				finishedAttempt("test-api", 3, 2, "failed", ""),
				finishedAttempt("test-api", 1, 1, "failed", "agent_lost"),
				finishedAttempt("test-api", 2, 2, "failed", "timeout"),
			)
			got := attemptHistorySection(t, detail, view, "test-api")
			want := "attempt 1: failed (agent_lost).\n" +
				"then: started again on a new claim. Run status does not record why the job was claimed again.\n" +
				"attempt 2: failed (timeout).\n" +
				"then: retried on the same claim under the job's retry policy, application retry 1.\n" +
				"attempt 3: failed.\n" +
				"then: the job finished failed after 1 application retry. Run status does not record why no further attempt ran."
			if got != want {
				t.Fatalf("attempt history:\n%s", got)
			}
		})
	}
}

func TestRunStatusDoesNotReadRunnerLossFromAReportedFailureCode(t *testing.T) {
	retried := runWith([]controllerwire.JobDetail{doneJob("step", "success", "", 2, 1)},
		finishedAttempt("step", 1, 1, "failed", "agent_lost"),
		finishedAttempt("step", 2, 1, "success", ""),
	)
	got := attemptHistorySection(t, retried, "summary", "step")
	if got != "attempt 1: failed (agent_lost).\nthen: retried on the same claim under the job's retry policy, application retry 1.\nattempt 2: success.\nthen: the job finished success." {
		t.Fatalf("same-claim retry after a reported agent_lost:\n%s", got)
	}

	reported := runWith([]controllerwire.JobDetail{doneJob("step", "failed", "agent_lost", 1, 1)}, finishedAttempt("step", 1, 1, "failed", "agent_lost"))
	var out strings.Builder
	if err := writeRunDetail(&out, reported, runStatusOptions{format: "pretty"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "attempts:") {
		t.Fatalf("single attempt matching its job needs no history:\n%s", out.String())
	}
}

func TestRunStatusReportsTheJobEndAfterAnAttemptWithoutClaimingALimit(t *testing.T) {
	cases := map[string]struct {
		job      controllerwire.JobDetail
		attempts []controllerwire.AttemptDetail
		want     string
	}{
		"job timed out after its only attempt": {
			job:      doneJob("job", "failed", "queue_timeout", 1, 1),
			attempts: []controllerwire.AttemptDetail{finishedAttempt("job", 1, 1, "failed", "agent_lost")},
			want:     "attempt 1: failed (agent_lost).\nthen: the job failed (queue_timeout) before another attempt started.",
		},
		"failed before another attempt at the same finish time": {
			job:      doneJob("job", "failed", "queue_timeout", 2, 3),
			attempts: []controllerwire.AttemptDetail{finishedAttempt("job", 1, 1, "failed", "agent_lost"), finishedAttempt("job", 2, 2, "failed", "agent_lost")},
			want:     "attempt 1: failed (agent_lost).\nthen: started again on a new claim. Run status does not record why the job was claimed again.\nattempt 2: failed (agent_lost).\nthen: the job failed (queue_timeout) before another attempt started.",
		},
		"cancelled before another attempt": {
			job:      doneJob("job", "cancelled", "", 1, 2),
			attempts: []controllerwire.AttemptDetail{finishedAttempt("job", 1, 1, "failed", "agent_lost")},
			want:     "attempt 1: failed (agent_lost).\nthen: the job finished cancelled before another attempt started.",
		},
		"pending after the attempt": {
			job:      controllerwire.JobDetail{ID: "job", Status: "pending", Attempt: 1, Generation: 1},
			attempts: []controllerwire.AttemptDetail{finishedAttempt("job", 1, 1, "failed", "agent_lost")},
			want:     "attempt 1: failed (agent_lost).\nthen: the job is pending. No attempt after attempt 1 has started.",
		},
		"launcher rejection after a retry": {
			job:      doneJob("job", "failed", "pod_rejected", 2, 1),
			attempts: []controllerwire.AttemptDetail{finishedAttempt("job", 1, 1, "failed", "sdk_error"), finishedAttempt("job", 2, 1, "failed", "pod_rejected")},
			want:     "attempt 1: failed (sdk_error).\nthen: retried on the same claim under the job's retry policy, application retry 1.\nattempt 2: failed (pod_rejected).\nthen: the job finished failed after 1 application retry. Run status does not record why no further attempt ran.",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := attemptHistorySection(t, runWith([]controllerwire.JobDetail{tc.job}, tc.attempts...), "summary", "job")
			if got != tc.want {
				t.Fatalf("attempt history:\n%s", got)
			}
		})
	}
}

func TestRunStatusDoesNotExplainTransitionsInPartialAttemptHistory(t *testing.T) {
	unfinished := finishedAttempt("job", 1, 1, "failed", "agent_lost")
	unfinished.FinishedAt = nil
	cases := map[string]struct {
		job      controllerwire.JobDetail
		attempts []controllerwire.AttemptDetail
		want     string
	}{
		"open attempt on completed job": {
			job:      doneJob("job", "failed", "", 1, 1),
			attempts: []controllerwire.AttemptDetail{{JobID: "job", Attempt: 1, Generation: 1}},
			want:     "attempt 1: no outcome recorded.\nnote: an attempt has no recorded end, so run status does not explain how one attempt led to the next.",
		},
		"missing generations": {
			job:      doneJob("job", "failed", "", 2, 0),
			attempts: []controllerwire.AttemptDetail{finishedAttempt("job", 1, 0, "failed", "agent_lost"), finishedAttempt("job", 2, 0, "failed", "")},
			want:     "attempt 1: failed (agent_lost).\nattempt 2: failed.\nnote: some attempts have no valid claim generation, so run status does not explain how one attempt led to the next.",
		},
		"missing trailing attempt": {
			job:      doneJob("job", "success", "", 3, 1),
			attempts: []controllerwire.AttemptDetail{finishedAttempt("job", 1, 1, "failed", ""), finishedAttempt("job", 2, 1, "failed", "")},
			want:     "attempt 1: failed.\nattempt 2: failed.\nnote: some of this job's attempts are missing from the run record, so run status does not explain how one attempt led to the next.",
		},
		"gapped ordinals": {
			job:      doneJob("job", "failed", "", 3, 1),
			attempts: []controllerwire.AttemptDetail{finishedAttempt("job", 1, 1, "failed", ""), finishedAttempt("job", 3, 1, "failed", "")},
			want:     "attempt 1: failed.\nattempt 3: failed.\nnote: some of this job's attempts are missing from the run record, so run status does not explain how one attempt led to the next.",
		},
		"outcome without finish time": {
			job:      controllerwire.JobDetail{ID: "job", Status: "pending", Attempt: 2, Generation: 2},
			attempts: []controllerwire.AttemptDetail{unfinished, finishedAttempt("job", 2, 2, "failed", "")},
			want:     "attempt 1: failed (agent_lost), with no finish time recorded.\nattempt 2: failed.\nnote: some attempts have an outcome without a finish time or a finish time without an outcome, so run status does not explain how one attempt led to the next.",
		},
		"finish time without outcome": {
			job:      doneJob("job", "failed", "", 2, 1),
			attempts: []controllerwire.AttemptDetail{finishedAttempt("job", 1, 1, "", ""), finishedAttempt("job", 2, 1, "failed", "")},
			want:     "attempt 1: no outcome recorded.\nattempt 2: failed.\nnote: some attempts have an outcome without a finish time or a finish time without an outcome, so run status does not explain how one attempt led to the next.",
		},
		"published attempt without earlier attempts": {
			job:      doneJob("job", "success", "", 3, 1),
			attempts: []controllerwire.AttemptDetail{finishedAttempt("job", 3, 1, "success", "")},
			want:     "attempt 3: success.\nnote: some of this job's attempts are missing from the run record, so run status does not explain how one attempt led to the next.",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := attemptHistorySection(t, runWith([]controllerwire.JobDetail{tc.job}, tc.attempts...), "summary", "job")
			if got != tc.want {
				t.Fatalf("attempt history:\n%s", got)
			}
			noInferredCause(t, got)
		})
	}
}

func TestRunStatusOmitsAttemptHistoryForSingleOrdinaryAttempt(t *testing.T) {
	running := time.Unix(1, 0).UTC()
	detail := runWith([]controllerwire.JobDetail{doneJob("build", "failed", "sdk_error", 1, 1), {ID: "deploy", Status: "running", Attempt: 1, Generation: 1}},
		finishedAttempt("build", 1, 1, "failed", "sdk_error"),
		controllerwire.AttemptDetail{JobID: "deploy", Attempt: 1, Generation: 1, StartedAt: &running},
	)
	for _, job := range []string{"build", "deploy"} {
		if got := attemptHistorySection(t, detail, "summary", job); got != "" {
			t.Fatalf("%s should have no attempt history:\n%s", job, got)
		}
	}
}

func TestRunStatusShowsRunningAttemptAfterNewClaim(t *testing.T) {
	running := time.Unix(3, 0).UTC()
	detail := runWith([]controllerwire.JobDetail{{ID: "resumed", Status: "running", Attempt: 2, Generation: 2}},
		finishedAttempt("resumed", 1, 1, "failed", ""),
		controllerwire.AttemptDetail{JobID: "resumed", Attempt: 2, Generation: 2, StartedAt: &running},
	)
	got := attemptHistorySection(t, detail, "summary", "resumed")
	if got != "attempt 1: failed.\nthen: started again on a new claim. Run status does not record why the job was claimed again.\nattempt 2: running." {
		t.Fatalf("attempt history:\n%s", got)
	}
}

func TestRunStatusPlainAndJSONOmitAttemptHistory(t *testing.T) {
	detail := runWith([]controllerwire.JobDetail{doneJob("test-api", "failed", "", 2, 2)},
		finishedAttempt("test-api", 1, 1, "failed", "agent_lost"),
		finishedAttempt("test-api", 2, 2, "failed", ""),
	)
	for _, format := range []string{"plain", "json"} {
		var out strings.Builder
		if err := renderObservedRun(t.Context(), &statusReader{details: []controllerwire.RunDetail{detail}}, &out, detail, runStatusOptions{format: format}, nil); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "attempts:") || strings.Contains(out.String(), "then:") {
			t.Fatalf("%s output carries attempt history:\n%s", format, out.String())
		}
		if format == "json" {
			var decoded controllerwire.RunDetail
			if err := json.Unmarshal([]byte(out.String()), &decoded); err != nil {
				t.Fatal(err)
			}
			if len(decoded.Attempts) != 2 || decoded.Attempts[0].Reason != "agent_lost" {
				t.Fatalf("JSON attempts changed: %+v", decoded.Attempts)
			}
		}
	}
}

func jobRowDetail(t *testing.T, detail controllerwire.RunDetail, format, job string) string {
	t.Helper()
	var out strings.Builder
	if err := writeRunDetail(&out, detail, runStatusOptions{format: format}); err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(out.String()) {
		if fields := strings.Split(strings.TrimSuffix(line, "\n"), "\t"); len(fields) == 9 && fields[0] == job {
			return fields[5]
		}
	}
	t.Fatalf("%s output has no row for %s:\n%s", format, job, out.String())
	return ""
}

func TestRunStatusDetailShowsTheFinalAttemptReasonOnlyWhenItEndedTheJob(t *testing.T) {
	queued := doneJob("job", "failed", "queue_timeout", 2, 2)
	queued.StatusDetail = "queue_timeout: timed out waiting to start"
	running := controllerwire.JobDetail{ID: "job", Status: "running", Attempt: 1, Generation: 1}
	long := "line one\nline two " + strings.Repeat("x", 400)
	longStep := strings.Repeat("界", 80)
	cases := map[string]struct {
		job      controllerwire.JobDetail
		attempts []controllerwire.AttemptDetail
		steps    []controllerwire.StepDetail
		want     string
	}{
		"lease lapsed at the disruption cap": {
			job:      doneJob("job", "failed", "", 3, 3),
			attempts: []controllerwire.AttemptDetail{finishedAttempt("job", 1, 1, "failed", "agent_lost"), finishedAttempt("job", 2, 2, "failed", "agent_lost"), finishedAttempt("job", 3, 3, "failed", "agent_lost")},
			want:     "agent_lost",
		},
		"only attempt carries the reason": {
			job:      doneJob("job", "failed", "", 1, 1),
			attempts: []controllerwire.AttemptDetail{finishedAttempt("job", 1, 1, "failed", "reported_by_job")},
			want:     "reported_by_job",
		},
		"job's own explanation": {
			job:      queued,
			attempts: []controllerwire.AttemptDetail{finishedAttempt("job", 1, 1, "failed", "agent_lost"), finishedAttempt("job", 2, 2, "failed", "agent_lost")},
			want:     "queue_timeout: timed out waiting to start",
		},
		"job reason without a detail": {
			job:      doneJob("job", "failed", "pod_rejected", 1, 1),
			attempts: []controllerwire.AttemptDetail{finishedAttempt("job", 1, 1, "failed", "agent_lost")},
		},
		"job code returned an error": {
			job:      doneJob("job", "failed", "", 1, 1),
			attempts: []controllerwire.AttemptDetail{finishedAttempt("job", 1, 1, "failed", "sdk_error")},
			steps:    []controllerwire.StepDetail{{JobID: "job", ID: "deploy", Attempt: 1, Status: "failed", Outcome: "failed"}},
			want:     "step deploy failed",
		},
		"long step in an attempt explanation": {
			job:      doneJob("job", "failed", "", 1, 1),
			attempts: []controllerwire.AttemptDetail{finishedAttempt("job", 1, 1, "failed", "sdk_error")},
			steps:    []controllerwire.StepDetail{{JobID: "job", ID: longStep, Attempt: 1, Status: "failed", Outcome: "failed"}},
			want:     opsview.DisplayText("step "+longStep+" failed", failureLineBytes),
		},
		"final attempt from an earlier claim": {
			job:      doneJob("job", "failed", "", 2, 3),
			attempts: []controllerwire.AttemptDetail{finishedAttempt("job", 1, 1, "failed", "agent_lost"), finishedAttempt("job", 2, 2, "failed", "agent_lost")},
		},
		"missing earlier attempt": {
			job:      doneJob("job", "failed", "", 3, 3),
			attempts: []controllerwire.AttemptDetail{finishedAttempt("job", 1, 1, "failed", "agent_lost"), finishedAttempt("job", 3, 3, "failed", "agent_lost")},
		},
		"duplicate final attempt": {
			job:      doneJob("job", "failed", "", 1, 1),
			attempts: []controllerwire.AttemptDetail{finishedAttempt("job", 1, 1, "failed", "agent_lost"), finishedAttempt("job", 1, 1, "failed", "timeout")},
		},
		"final attempt ended differently": {
			job:      doneJob("job", "failed", "", 1, 1),
			attempts: []controllerwire.AttemptDetail{finishedAttempt("job", 1, 1, "success", "agent_lost")},
		},
		"cancelled job": {
			job:      doneJob("job", "cancelled", "", 1, 1),
			attempts: []controllerwire.AttemptDetail{finishedAttempt("job", 1, 1, "failed", "agent_lost")},
		},
		"running job": {
			job:      running,
			attempts: []controllerwire.AttemptDetail{{JobID: "job", Attempt: 1, Generation: 1, Outcome: "failed", Reason: "agent_lost"}},
		},
		"multi-line reported reason": {
			job:      doneJob("job", "failed", "", 1, 1),
			attempts: []controllerwire.AttemptDetail{finishedAttempt("job", 1, 1, "failed", long)},
			want:     opsview.DisplayText(long, failureLineBytes),
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			detail := runWith([]controllerwire.JobDetail{tc.job}, tc.attempts...)
			detail.Steps = tc.steps
			for _, format := range []string{"plain", "pretty"} {
				if got := jobRowDetail(t, detail, format, "job"); got != tc.want {
					t.Fatalf("%s detail = %q, want %q", format, got, tc.want)
				}
			}
		})
	}
}

func TestRunStatusJSONKeepsTheAttemptReasonOutOfJobDetail(t *testing.T) {
	detail := runWith([]controllerwire.JobDetail{doneJob("job", "failed", "", 1, 1)}, finishedAttempt("job", 1, 1, "failed", "agent_lost"))
	var out strings.Builder
	if err := renderObservedRun(t.Context(), &statusReader{details: []controllerwire.RunDetail{detail}}, &out, detail, runStatusOptions{format: "json"}, nil); err != nil {
		t.Fatal(err)
	}
	var decoded controllerwire.RunDetail
	if err := json.Unmarshal([]byte(out.String()), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Jobs[0].StatusDetail != "" || decoded.Jobs[0].Reason != "" || decoded.Attempts[0].Reason != "agent_lost" {
		t.Fatalf("JSON detail changed: jobs %+v attempts %+v", decoded.Jobs, decoded.Attempts)
	}
}
