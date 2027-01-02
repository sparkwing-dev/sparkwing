package capacity

import (
	"math"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/store"
)

const (
	MinSamples = 3

	coldStartFraction = 0.5

	measuredCoreFloor = 0.1

	WarmStartMultiple = 1.0

	SustainedPercentile = 0.80
)

type Resolution struct {
	Cores            float64
	MemoryBytes      int64
	Source           store.CostSource
	ExpectedDuration time.Duration
}

// Resolve computes the capacity view's resource estimate for a pipeline.
// Admission and billing do not read it.
func Resolve(profile *store.PipelineProfile, numCPU int) Resolution {
	res := Resolution{}
	if profile != nil {
		res.ExpectedDuration = profile.P50Duration
	}
	if profile == nil || !profile.CPUMeasured {
		res.Cores = coldStartCores(numCPU)
		res.Source = store.CostSourceDefault
		return res
	}
	if profile.SampleCount >= MinSamples {
		res.Cores = math.Max(chargedCores(profile), measuredCoreFloor)
		res.MemoryBytes = profile.PeakMemoryBytes
		res.Source = store.CostSourceMeasured
		return res
	}
	return measuringResolution(res, profile, numCPU)
}

func chargedCores(profile *store.PipelineProfile) float64 {
	if profile.SustainedCores > 0 {
		return profile.SustainedCores
	}
	return profile.PeakCores
}

func carriedCores(profile *store.PipelineProfile) float64 {
	if profile.PrevSustainedCores > 0 {
		return profile.PrevSustainedCores
	}
	return profile.PrevPeakCores
}

func measuringResolution(res Resolution, profile *store.PipelineProfile, numCPU int) Resolution {
	prevCores, prevMem := carriedCores(profile), profile.PrevPeakMemoryBytes

	cores := coldStartCores(numCPU)
	res.Source = store.CostSourceDefault
	if prevCores > 0 {
		cores = WarmStartMultiple * prevCores
		res.Source = store.CostSourceMeasuring
	}
	res.Cores = math.Max(cores, measuredCoreFloor)

	res.MemoryBytes = prevMem
	return res
}

func coldStartCores(numCPU int) float64 {
	half := math.Ceil(coldStartFraction * float64(numCPU))
	return math.Max(1, half)
}
