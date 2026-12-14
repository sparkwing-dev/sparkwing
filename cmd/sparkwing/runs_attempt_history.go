package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/opsview"
)

// safety: the store writes this reason only when a started attempt's claim lapses without a report.
const attemptRunnerLost = "agent_lost"

// safety: a claim starts one attempt, and only an application retry adds another under the same claim generation.
func writeAttemptHistory(text *strings.Builder, detail controllerwire.RunDetail) {
	byJob := map[string][]controllerwire.AttemptDetail{}
	for _, attempt := range detail.Attempts {
		byJob[attempt.JobID] = append(byJob[attempt.JobID], attempt)
	}
	for _, job := range detail.Jobs {
		attempts := byJob[job.ID]
		if len(attempts) < 2 && !slices.ContainsFunc(attempts, runnerLost) {
			continue
		}
		slices.SortFunc(attempts, func(a, b controllerwire.AttemptDetail) int { return cmp.Compare(a.Attempt, b.Attempt) })
		fmt.Fprintf(text, "%s attempts:\n", opsview.DisplayText(job.ID))
		retries, losses := 0, 0
		for i, attempt := range attempts {
			fmt.Fprintf(text, "  attempt %d: %s\n", attempt.Attempt, attemptCause(attempt))
			if runnerLost(attempt) {
				losses++
			}
			var decision string
			switch {
			case i+1 == len(attempts):
				decision = attemptStop(job, attempt, retries, losses)
			case attempts[i+1].Generation == attempt.Generation:
				retries++
				decision = fmt.Sprintf("retried on the same claim under the job's retry policy, application retry %d.", retries)
			case runnerLost(attempt):
				decision = fmt.Sprintf("requeued on a new claim after runner loss %d.", losses)
			default:
				decision = "started again on a new claim."
			}
			if decision != "" {
				fmt.Fprintf(text, "  then: %s\n", decision)
			}
		}
	}
}

func runnerLost(attempt controllerwire.AttemptDetail) bool {
	return attempt.Outcome == "failed" && attempt.Reason == attemptRunnerLost
}

func attemptCause(attempt controllerwire.AttemptDetail) string {
	switch {
	case attempt.FinishedAt == nil:
		return "running."
	case runnerLost(attempt):
		return "failed (agent_lost). The runner stopped renewing its claim before reporting a result, so whether the job's code finished is unknown."
	case attempt.Reason != "":
		return fmt.Sprintf("%s (%s).", opsview.DisplayText(attempt.Outcome), opsview.DisplayText(attempt.Reason))
	}
	return opsview.DisplayText(attempt.Outcome) + "."
}

func attemptStop(job controllerwire.JobDetail, last controllerwire.AttemptDetail, retries, losses int) string {
	if last.FinishedAt == nil {
		return ""
	}
	if runnerLost(last) {
		// safety: the lapse that fails a job at the runner-loss limit closes its attempt and the job in one write,
		// so they share a finish time; a requeued job that fails later for another reason does not.
		if job.Status == "done" && job.Outcome == "failed" && job.FinishedAt != nil && job.FinishedAt.Equal(*last.FinishedAt) {
			return fmt.Sprintf("stopped after runner loss %d, the limit for requeueing after runner loss.", losses)
		}
		return fmt.Sprintf("requeued after runner loss %d. No later attempt has started.", losses)
	}
	if job.Status != "done" {
		return ""
	}
	switch last.Outcome {
	case "cancelled":
		return "stopped because the job was cancelled."
	case "failed":
		plural := "retries"
		if retries == 1 {
			plural = "retry"
		}
		return fmt.Sprintf("stopped after %d application %s. Run status does not record the job's retry limit.", retries, plural)
	}
	return ""
}
