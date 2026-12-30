package controller

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/capacity"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func (s *Server) handleGetPipelineProfile(w http.ResponseWriter, r *http.Request, a capability.Authorized) error {
	tenant, err := s.sizingReader(r.Context(), a.Target.Team)
	if err != nil {
		return err
	}
	prof, err := tenant.GetPipelineProfile(r.Context(), a.Target.Pipeline, a.Target.NodeID)
	if err != nil {
		return engineLookupError(err)
	}
	if prof == nil {
		return &apierr.Error{Code: apierr.NotFound, Message: "sizing record not found"}
	}
	writeJSON(w, http.StatusOK, controllerwire.PipelineProfile(*prof))
	return nil
}

func runProfileObservations(ctx context.Context, t *store.Tenant, run *store.Run) (map[string]store.ProfileObservation, error) {
	observations := map[string]store.ProfileObservation{}
	if run == nil || run.Pipeline == "" {
		return observations, nil
	}
	nodes, err := t.ListNodes(ctx, run.ID)
	if err != nil {
		return nil, err
	}
	var measuredJobs []store.ProfileObservation
	runValid := true
	for _, n := range nodes {
		if n.Outcome == "memoized" {
			continue
		}
		attempts := 0
		for _, attempt := range n.ExecutionAttempts {
			if attempt.RunID == run.ID {
				attempts++
			}
		}
		if n.Status != "done" || n.Outcome != "success" || n.AttemptsConsumed > 1 || attempts > 1 {
			runValid = false
			continue
		}
		samples, err := t.ListNodeMetrics(ctx, run.ID, n.NodeID)
		if err != nil {
			return nil, err
		}
		if len(samples) == 0 {
			runValid = false
			continue
		}
		peakCores, peakMem, hasCPU := samplePeaks(samples)
		if !hasCPU {
			runValid = false
			continue
		}
		partial := false
		for _, sample := range samples {
			partial = partial || sample.Kind == store.MetricPartial
		}
		job := store.ProfileObservation{
			Partial:         partial,
			Duration:        elapsed(n.StartedAt, n.FinishedAt),
			PeakCores:       peakCores,
			SustainedCores:  sustainedCores(samples),
			PeakMemoryBytes: peakMem,
			CPUMeasured:     true,
		}
		observations[n.NodeID] = job
		measuredJobs = append(measuredJobs, job)
	}
	// safety: worker timestamps do not establish simultaneous resource usage.
	if len(measuredJobs) != 1 || !runValid {
		return observations, nil
	}
	rollup := measuredJobs[0]
	rollup.Duration = elapsed(&run.StartedAt, run.FinishedAt)
	observations[""] = rollup
	return observations, nil
}

func samplePeaks(samples []store.MetricSample) (float64, int64, bool) {
	var hasCPU, unknown bool
	var cores float64
	var mem int64
	for _, s := range samples {
		unknown = unknown || s.Kind == store.MetricUnknown
		if s.Kind == store.MetricInterval {
			hasCPU = true
			cores = max(cores, float64(s.CPUMillicores)/1000.0)
		}
		if s.MemoryBytes > mem {
			mem = s.MemoryBytes
		}
	}
	return cores, mem, hasCPU && !unknown
}

// safety: a mostly idle job's percentile is zero, which the store would replace with the peak, so the mean is the
// floor. The caller has checked that samples hold an interval.
func sustainedCores(samples []store.MetricSample) float64 {
	var millicores []float64
	var total float64
	for _, s := range samples {
		if s.Kind == store.MetricInterval {
			millicores = append(millicores, float64(s.CPUMillicores))
			total += float64(s.CPUMillicores)
		}
	}
	mean := total / float64(len(millicores))
	return max(store.NearestRankPercentile(millicores, capacity.SustainedPercentile), mean) / 1000
}

func elapsed(start, finish *time.Time) time.Duration {
	if start == nil || finish == nil {
		return 0
	}
	return max(0, finish.Sub(*start))
}

// safety: a wire caller cannot post a negative or an implausible usage figure.
const (
	maxProfileDuration = 365 * 24 * time.Hour
	maxProfileBytes    = 1 << 50
)

func boundedProfileValue(name string, value, limit float64) error {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return fmt.Errorf("%s must be a finite number", name)
	}
	if value < 0 {
		return fmt.Errorf("%s must be >= 0", name)
	}
	if value > limit {
		return fmt.Errorf("%s exceeds the %g ceiling", name, limit)
	}
	return nil
}
