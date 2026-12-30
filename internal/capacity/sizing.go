package capacity

import (
	"sort"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

const ceilingNote = "The daemon caps a measured or measuring charge at the machine's grantable " +
	"headroom when it admits a run, so a run on a busy host can hold less than the charge above."

// Sizing reports every pipeline in rows, ordered by name.
func Sizing(rows []store.PipelineProfile, numCPU int) []controllerwire.SizingDetail {
	grouped := groupProfiles(rows)
	out := make([]controllerwire.SizingDetail, 0, len(grouped))
	for _, g := range grouped {
		out = append(out, sizingDetail(g, numCPU))
	}
	return out
}

// Explain shows how one pipeline's charge was resolved. rows are that
// pipeline's profiles and samples its rollup window.
func Explain(rows []store.PipelineProfile, samples []store.ProfileSample, numCPU int) controllerwire.SizingExplanation {
	g := groupProfiles(rows)[0]
	return controllerwire.SizingExplanation{
		MachineCores: numCPU,
		Constants:    SizingConstants(numCPU),
		Sizing:       sizingDetail(g, numCPU),
		Chain:        chargeChain(g.rollup, numCPU),
		Samples:      sampleRows(samples),
		Selections:   selectionsFor(g.rollup, samples),
		CeilingNote:  ceilingNote,
	}
}

type profileGroup struct {
	rollup store.PipelineProfile
	nodes  []store.PipelineProfile
}

func groupProfiles(rows []store.PipelineProfile) []profileGroup {
	byPipeline := map[string]*profileGroup{}
	order := []string{}
	for _, p := range rows {
		g, ok := byPipeline[p.Pipeline]
		if !ok {
			g = &profileGroup{rollup: store.PipelineProfile{Pipeline: p.Pipeline}}
			byPipeline[p.Pipeline] = g
			order = append(order, p.Pipeline)
		}
		if p.NodeID == "" {
			g.rollup = p
			continue
		}
		g.nodes = append(g.nodes, p)
	}
	out := make([]profileGroup, 0, len(order))
	for _, name := range order {
		g := byPipeline[name]
		sort.Slice(g.nodes, func(i, j int) bool { return g.nodes[i].NodeID < g.nodes[j].NodeID })
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].rollup.Pipeline < out[j].rollup.Pipeline })
	return out
}

// SizingConstants returns the terms charges are resolved with on a machine of numCPU cores.
func SizingConstants(numCPU int) controllerwire.SizingConstants {
	return controllerwire.SizingConstants{
		MinSamples:          MinSamples,
		ChargePercentile:    chargePercentile,
		SustainedPercentile: SustainedPercentile,
		WarmStartMultiple:   WarmStartMultiple,
		ColdStartCores:      coldStartCores(numCPU),
	}
}

const chargePercentile = 0.95

func sizingDetail(g profileGroup, numCPU int) controllerwire.SizingDetail {
	out := controllerwire.SizingDetail{
		Pipeline: g.rollup.Pipeline,
		Charge:   chargeOf(Resolve(&g.rollup, numCPU, g.rollup.PlanHash), g.rollup),
		Jobs:     []controllerwire.JobSizing{},
	}
	// safety: a row without measured CPU holds no current window, so its zeros are not measurements.
	if g.rollup.CPUMeasured {
		out.Rollup = new(measurements(g.rollup))
	}
	for _, job := range g.nodes {
		if job.CPUMeasured {
			out.Jobs = append(out.Jobs, controllerwire.JobSizing{JobID: job.NodeID, SizingMeasurements: measurements(job)})
		}
	}
	return out
}

func measurements(p store.PipelineProfile) controllerwire.SizingMeasurements {
	return controllerwire.SizingMeasurements{
		P50Duration:         p.P50Duration,
		P99Duration:         p.P99Duration,
		PeakCores:           p.PeakCores,
		PeakMemoryBytes:     p.PeakMemoryBytes,
		SustainedCores:      p.SustainedCores,
		SampleCount:         p.SampleCount,
		CPUP50:              p.CPUP50,
		CPUP95:              p.CPUP95,
		MemoryP50Bytes:      p.MemoryP50Bytes,
		MemoryP95Bytes:      p.MemoryP95Bytes,
		UpdatedAt:           p.UpdatedAt.UTC(),
		PlanHash:            p.PlanHash,
		PrevPeakCores:       p.PrevPeakCores,
		PrevPeakMemoryBytes: p.PrevPeakMemoryBytes,
		PrevSustainedCores:  p.PrevSustainedCores,
	}
}

func chargeOf(res Resolution, rollup store.PipelineProfile) controllerwire.SizingCharge {
	basis, raw := coresBasis(res.Source, rollup)
	return controllerwire.SizingCharge{
		Cores:        res.Cores,
		MemoryBytes:  res.MemoryBytes,
		Source:       string(res.Source),
		Rationale:    wingwire.CostRationale(wingwire.CostSource(res.Source), rollup.SampleCount),
		CoresBasis:   basis,
		FloorApplied: res.Source != store.CostSourceDefault && res.Cores > raw,
	}
}

func coresBasis(source store.CostSource, rollup store.PipelineProfile) (string, float64) {
	switch source {
	case store.CostSourceMeasured:
		if rollup.SustainedCores > 0 || rollup.PeakCores == 0 {
			return "sustained_p95", rollup.SustainedCores
		}
		return "peak_p95", rollup.PeakCores
	case store.CostSourceMeasuring:
		return "prev_charge", WarmStartMultiple * carriedCores(&rollup)
	default:
		return "cold_start", 0
	}
}

func chargeChain(rollup store.PipelineProfile, numCPU int) []controllerwire.SizingStep {
	res := Resolve(&rollup, numCPU, rollup.PlanHash)
	source := res.Source

	measuredCores := rollup.SustainedCores
	measuredBasis := "sustained p95 across the window"
	if measuredCores == 0 && rollup.PeakCores > 0 {
		measuredCores = rollup.PeakCores
		measuredBasis = "peak p95; this profile predates sustained figures"
	}
	carried := carriedCores(&rollup)

	steps := []controllerwire.SizingStep{
		{
			Step:        "measured",
			Label:       "Measured profile",
			Cores:       measuredCores,
			MemoryBytes: rollup.PeakMemoryBytes,
			Eligible:    rollup.CPUMeasured && rollup.SampleCount >= MinSamples,
			Applied:     source == store.CostSourceMeasured,
			Detail:      measuredBasis + "; memory charges the p95 of the per-run peaks.",
		},
		{
			Step:        "prev_charge",
			Label:       "Warm start from the previous version",
			Cores:       WarmStartMultiple * carried,
			MemoryBytes: rollup.PrevPeakMemoryBytes,
			Eligible:    rollup.CPUMeasured && carried > 0,
			Applied:     source == store.CostSourceMeasuring,
			Detail:      "Charged while a structurally changed version re-measures its own samples.",
		},
		{
			Step:     "cold_start",
			Label:    "Cold-start default",
			Cores:    coldStartCores(numCPU),
			Eligible: true,
			Applied:  source == store.CostSourceDefault,
			Detail:   "Half the machine, so two unknown pipelines cannot hold capacity at once.",
		},
	}
	if basis, raw := coresBasis(source, rollup); source != store.CostSourceDefault && res.Cores > raw {
		steps = append(steps, controllerwire.SizingStep{
			Step:     "measured_floor",
			Label:    "Raised to the minimum measured charge",
			Cores:    res.Cores,
			Eligible: true,
			Applied:  true,
			Detail:   "The " + basis + " figure is below the floor a measured pipeline is still accounted for at.",
		})
	}
	return steps
}

func sampleRows(samples []store.ProfileSample) []controllerwire.SizingSample {
	out := make([]controllerwire.SizingSample, 0, len(samples))
	for i, s := range samples {
		out = append(out, controllerwire.SizingSample{
			Index:           i,
			Duration:        s.Duration,
			PeakCores:       s.PeakCores,
			SustainedCores:  s.SustainedCores,
			PeakMemoryBytes: s.PeakMemoryBytes,
		})
	}
	return out
}

func selectionsFor(rollup store.PipelineProfile, samples []store.ProfileSample) controllerwire.SizingSelections {
	sustained := make([]float64, len(samples))
	peaks := make([]float64, len(samples))
	mems := make([]float64, len(samples))
	durations := make([]float64, len(samples))
	for i, s := range samples {
		sustained[i] = s.SustainedCores
		peaks[i] = s.PeakCores
		mems[i] = float64(s.PeakMemoryBytes)
		durations[i] = float64(s.Duration)
	}

	coresField, coresValues, coresStored := "sustained_cores", sustained, rollup.SustainedCores
	if rollup.SustainedCores == 0 && rollup.PeakCores > 0 {
		coresField, coresValues, coresStored = "peak_cores", peaks, rollup.PeakCores
	}
	return controllerwire.SizingSelections{
		Cores:  selectionAt(coresField, coresValues, chargePercentile, coresStored),
		Memory: selectionAt("peak_memory_bytes", mems, chargePercentile, float64(rollup.PeakMemoryBytes)),

		DurationP50: selectionAtMS("duration", durations, 0.50, float64(rollup.P50Duration)),
		DurationP99: selectionAtMS("duration", durations, 0.99, float64(rollup.P99Duration)),
	}
}

func selectionAt(field string, values []float64, q, stored float64) controllerwire.SizingSelection {
	sel := controllerwire.SizingSelection{
		Field:      field,
		Percentile: q,
		Count:      len(values),
		Index:      -1,
		Stored:     stored,
	}
	if len(values) == 0 {
		sel.Unmeasured = true
		sel.Matches = stored == 0
		return sel
	}
	sel.Index = store.NearestRankIndex(values, q)
	sel.Rank = nearestRankOneBased(len(values), q)
	sel.Value = store.NearestRankPercentile(values, q)
	sel.Matches = sel.Value == stored
	return sel
}

func selectionAtMS(field string, values []float64, q, stored float64) controllerwire.SizingSelection {
	sel := selectionAt(field, values, q, stored)
	if len(values) > 0 {
		sel.Matches = int64(sel.Value)/int64(time.Millisecond) == int64(stored)/int64(time.Millisecond)
	}
	return sel
}

func nearestRankOneBased(n int, q float64) int {
	positions := make([]float64, n)
	for i := range positions {
		positions[i] = float64(i)
	}
	return store.NearestRankIndex(positions, q) + 1
}
