package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/opsview"
)

// safety: only an application retry adds an attempt under one claim generation, so complete history proves retries.
// A job's own code can report any failure reason, agent_lost included, so reasons are shown, never read as causes.
func writeAttemptHistory(text *strings.Builder, detail controllerwire.RunDetail, byJob map[string][]controllerwire.AttemptDetail) {
	for _, job := range detail.Jobs {
		attempts := byJob[job.ID]
		if len(attempts) == 0 {
			continue
		}
		gap := attemptHistoryGap(job, attempts)
		last := attempts[len(attempts)-1]
		sameEnd := job.Status == "done" && job.Outcome == last.Outcome &&
			(job.Reason == "" || last.Reason == "" || job.Reason == last.Reason) &&
			(job.Generation <= 0 || job.Generation == last.Generation)
		if len(attempts) == 1 && gap == "" && (last.FinishedAt == nil || sameEnd) {
			continue
		}
		fmt.Fprintf(text, "%s attempts:\n", opsview.DisplayText(job.ID))
		retries := 0
		for i, attempt := range attempts {
			fmt.Fprintf(text, "  attempt %d: %s\n", attempt.Attempt, recordedAttempt(attempt, gap == ""))
			if gap != "" {
				continue
			}
			var next string
			switch {
			case i+1 == len(attempts):
				next = jobAfterLastAttempt(job, attempt, retries)
			case attempts[i+1].Generation == attempt.Generation:
				retries++
				next = fmt.Sprintf("retried on the same claim under the job's retry policy, application retry %d.", retries)
			default:
				next = "started again on a new claim. Run status does not record why the job was claimed again."
			}
			if next != "" {
				fmt.Fprintf(text, "  then: %s\n", next)
			}
		}
		if gap != "" {
			fmt.Fprintf(text, "  note: %s, so run status does not explain how one attempt led to the next.\n", gap)
		}
	}
}

func attemptsByJob(detail controllerwire.RunDetail) map[string][]controllerwire.AttemptDetail {
	byJob := map[string][]controllerwire.AttemptDetail{}
	for _, attempt := range detail.Attempts {
		byJob[attempt.JobID] = append(byJob[attempt.JobID], attempt)
	}
	for _, attempts := range byJob {
		slices.SortFunc(attempts, func(a, b controllerwire.AttemptDetail) int { return cmp.Compare(a.Attempt, b.Attempt) })
	}
	return byJob
}

// safety: only complete history ties the attempt to the job's final ordinal, generation and outcome, and the job's
// own reason wins. A job's code can report any reason, so this one is shown as data, never read as a cause.
func finalAttemptReason(job controllerwire.JobDetail, attempts []controllerwire.AttemptDetail) string {
	if job.Status != "done" || job.Outcome != "failed" || job.Reason != "" || job.Generation <= 0 || len(attempts) == 0 || attemptHistoryGap(job, attempts) != "" {
		return ""
	}
	last := attempts[len(attempts)-1]
	if last.Outcome != job.Outcome || last.Generation != job.Generation {
		return ""
	}
	return last.Reason
}

func attemptHistoryGap(job controllerwire.JobDetail, attempts []controllerwire.AttemptDetail) string {
	for i, attempt := range attempts {
		if attempt.Attempt != int64(i+1) || job.Attempt != int64(len(attempts)) {
			return "some of this job's attempts are missing from the run record"
		}
		if attempt.Generation <= 0 || i > 0 && attempt.Generation < attempts[i-1].Generation {
			return "some attempts have no valid claim generation"
		}
		if (attempt.FinishedAt == nil) != (attempt.Outcome == "") {
			return "some attempts have an outcome without a finish time or a finish time without an outcome"
		}
		if attempt.FinishedAt == nil && (i+1 < len(attempts) || job.Status == "done") {
			return "an attempt has no recorded end"
		}
	}
	return ""
}

func recordedAttempt(attempt controllerwire.AttemptDetail, consistent bool) string {
	recorded := opsview.DisplayText(attempt.Outcome)
	if attempt.Reason != "" {
		recorded += " (" + opsview.DisplayText(attempt.Reason) + ")"
	}
	switch {
	case attempt.Outcome == "" && attempt.FinishedAt == nil && consistent:
		return "running."
	case attempt.Outcome == "":
		return "no outcome recorded."
	case attempt.FinishedAt == nil:
		return recorded + ", with no finish time recorded."
	}
	return recorded + "."
}

func jobAfterLastAttempt(job controllerwire.JobDetail, last controllerwire.AttemptDetail, retries int) string {
	switch {
	case last.FinishedAt == nil:
		return ""
	case job.Status != "done":
		return fmt.Sprintf("the job is %s. No attempt after attempt %d has started.", opsview.DisplayText(job.Status), last.Attempt)
	case job.Outcome != last.Outcome:
		return fmt.Sprintf("the job finished %s before another attempt started.", opsview.DisplayText(job.Outcome))
	case job.Outcome == "failed" && job.Reason != "" && last.Reason != "" && job.Reason != last.Reason:
		return fmt.Sprintf("the job failed (%s) before another attempt started.", opsview.DisplayText(job.Reason))
	case job.Outcome == "failed":
		plural := "retries"
		if retries == 1 {
			plural = "retry"
		}
		return fmt.Sprintf("the job finished failed after %d application %s. Run status does not record why no further attempt ran.", retries, plural)
	}
	return fmt.Sprintf("the job finished %s.", opsview.DisplayText(job.Outcome))
}
