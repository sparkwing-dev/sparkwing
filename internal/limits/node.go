package limits

import "time"

const (
	// MaxRetries bounds application retries under one claim.
	MaxRetries int = 10
	// MaxDisruptions bounds post-start lease-loss disruptions outside application retries; OOM remains ordinary job failure.
	MaxDisruptions int = 3
	// MaxChildrenPerRoot is the largest supported team descendant ceiling.
	MaxChildrenPerRoot int64 = 1000
	// MaxChildDepth bounds a child-run chain, counting the root run as one level.
	MaxChildDepth int = 10
	// MaxAnnotations bounds annotations per run.
	MaxAnnotations int = 1000
	// MaxEvents bounds events per run.
	MaxEvents int = 50000
	// MaxMetricSamples bounds metric samples per job.
	MaxMetricSamples int = 10000
	// ErrorBytes bounds UTF-8 head and tail error text after masking.
	ErrorBytes int64 = 8 << 10
	// failureBytes bounds structured failure record.
	failureBytes int64 = 64 << 10
	// AnnotationBytes bounds individual annotation and summary.
	AnnotationBytes int64 = 128 << 10
	// RunAnnotationBytes bounds annotations per run.
	RunAnnotationBytes int64 = 4 << 20
	// EventBytes bounds individual event.
	EventBytes int64 = 256 << 10
	// RunEventBytes bounds events per run.
	RunEventBytes int64 = 64 << 20
	// JobScratchBytes bounds fixed scratch volume for every runner Job.
	JobScratchBytes int64 = 20 << 30
	// AttemptLogBytes bounds logs per attempt.
	AttemptLogBytes int64 = 64 << 20
	// RetryBackoff bounds maximum application retry backoff.
	RetryBackoff time.Duration = 5 * time.Minute
	// CleanupTimeout bounds cleanup execution budget.
	CleanupTimeout time.Duration = 2 * time.Minute
)

// RetryWait is how long a claim waits before its ordinal-th retry: the initial backoff doubled each time, up to RetryBackoff.
func RetryWait(initial time.Duration, ordinal int) time.Duration {
	wait := min(initial, RetryBackoff)
	for i := 1; i < ordinal && wait > 0; i++ {
		if wait > RetryBackoff/2 {
			return RetryBackoff
		}
		wait *= 2
	}
	return max(0, wait)
}
