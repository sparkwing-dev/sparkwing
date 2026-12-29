package controllerwire

import (
	"context"
	"time"
)

// SizingMeasurements are one pipeline's or job's observed durations and usage.
// They are display figures, not admission authority. A zero is a measured
// zero: a pipeline or job without measurements carries none.
type SizingMeasurements struct {
	P50Duration         time.Duration `json:"p50_duration_ns"`
	P99Duration         time.Duration `json:"p99_duration_ns"`
	PeakCores           float64       `json:"peak_cores"`
	PeakMemoryBytes     int64         `json:"peak_memory_bytes"`
	SustainedCores      float64       `json:"sustained_cores"`
	SampleCount         int           `json:"sample_count"`
	CPUP50              float64       `json:"cpu_p50"`
	CPUP95              float64       `json:"cpu_p95"`
	MemoryP50Bytes      int64         `json:"memory_p50_bytes"`
	MemoryP95Bytes      int64         `json:"memory_p95_bytes"`
	UpdatedAt           time.Time     `json:"updated_at"`
	PlanHash            string        `json:"plan_hash,omitempty"`
	PrevPeakCores       float64       `json:"prev_peak_cores,omitempty"`
	PrevPeakMemoryBytes int64         `json:"prev_peak_memory_bytes,omitempty"`
	PrevSustainedCores  float64       `json:"prev_sustained_cores,omitempty"`
}

type JobSizing struct {
	JobID string `json:"job_id"`
	SizingMeasurements
}

// SizingCharge is the estimate the controller resolves for a pipeline and where
// it came from: Source is measured, measuring or default.
type SizingCharge struct {
	Cores        float64 `json:"cores"`
	MemoryBytes  int64   `json:"memory_bytes"`
	Source       string  `json:"source"`
	Rationale    string  `json:"rationale,omitempty"`
	CoresBasis   string  `json:"cores_basis"`
	FloorApplied bool    `json:"floor_applied,omitempty"`
}

// SizingDetail is one pipeline's learned sizing. Rollup is null until a run
// yields a pipeline-level measurement, which takes a run whose only job, not
// counting memoized ones, was measured.
type SizingDetail struct {
	Pipeline string              `json:"pipeline"`
	Charge   SizingCharge        `json:"charge"`
	Rollup   *SizingMeasurements `json:"rollup"`
	Jobs     []JobSizing         `json:"jobs"`
}

// SizingConstants are the fixed terms the controller resolves charges with.
type SizingConstants struct {
	MinSamples          int     `json:"min_samples"`
	ChargePercentile    float64 `json:"charge_percentile"`
	SustainedPercentile float64 `json:"sustained_percentile"`
	WarmStartMultiple   float64 `json:"warm_start_multiple"`
	ColdStartCores      float64 `json:"cold_start_cores"`
}

type SizingQuery struct {
	Pipeline string
	Limit    int
	Cursor   string
}

// SizingPage is GET /api/v1/sizing. The CLI and the dashboard both read it.
type SizingPage struct {
	MachineCores int             `json:"machine_cores"`
	Constants    SizingConstants `json:"constants"`
	Sizing       []SizingDetail  `json:"sizing"`
	NextCursor   string          `json:"next_cursor"`
	Truncated    bool            `json:"truncated"`
}

// SizingStep is one rung of the fallback chain a charge is resolved through.
type SizingStep struct {
	Step        string  `json:"step"`
	Label       string  `json:"label"`
	Cores       float64 `json:"cores"`
	MemoryBytes int64   `json:"memory_bytes"`
	Eligible    bool    `json:"eligible"`
	Applied     bool    `json:"applied"`
	Detail      string  `json:"detail,omitempty"`
}

// SizingSample is one run in a pipeline's stored window, oldest first.
type SizingSample struct {
	Index           int           `json:"index"`
	Duration        time.Duration `json:"duration_ns"`
	PeakCores       float64       `json:"peak_cores"`
	SustainedCores  float64       `json:"sustained_cores"`
	PeakMemoryBytes int64         `json:"peak_memory_bytes"`
}

// SizingSelection names the sample a percentile was ranked out of. Index is -1
// when no sample was ranked.
type SizingSelection struct {
	Field      string  `json:"field"`
	Percentile float64 `json:"percentile"`
	Rank       int     `json:"rank"`
	Count      int     `json:"count"`
	Index      int     `json:"index"`
	Value      float64 `json:"value"`
	Stored     float64 `json:"stored"`
	Matches    bool    `json:"matches"`
	Unmeasured bool    `json:"unmeasured,omitempty"`
}

type SizingSelections struct {
	Cores       SizingSelection `json:"cores"`
	Memory      SizingSelection `json:"memory"`
	DurationP50 SizingSelection `json:"duration_p50"`
	DurationP99 SizingSelection `json:"duration_p99"`
}

// SizingExplanation is GET /api/v1/sizing/explain: how one pipeline's charge
// was resolved, with the samples it was resolved from.
type SizingExplanation struct {
	MachineCores int              `json:"machine_cores"`
	Constants    SizingConstants  `json:"constants"`
	Sizing       SizingDetail     `json:"sizing"`
	Chain        []SizingStep     `json:"chain"`
	Samples      []SizingSample   `json:"samples"`
	Selections   SizingSelections `json:"selections"`
	CeilingNote  string           `json:"ceiling_note"`
}

// SizingReset selects learned samples. Repository authorization and team
// come from the controller.
type SizingReset struct {
	Pipeline     string `json:"pipeline,omitempty"`
	AllPipelines bool   `json:"all_pipelines"`
}

type SizingResetSummary struct {
	Pipelines      []string `json:"pipelines"`
	RowsDeleted    int64    `json:"rows_deleted"`
	SamplesDropped int64    `json:"samples_dropped"`
}

// SizingManager reads controller-owned measurements. Reset needs a C2 route;
// until one exists the HTTP adapter returns policy_missing without a request.
type SizingManager interface {
	ListSizing(context.Context, SizingQuery) (SizingPage, error)
	ResetSizing(context.Context, SizingReset) (SizingResetSummary, error)
}
