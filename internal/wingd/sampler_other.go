//go:build !darwin && !linux && !windows

package wingd

import (
	"errors"
	"runtime"
)

func sampleHost() (HostStat, error) {
	return HostStat{TotalCores: float64(runtime.NumCPU())}, nil
}

func (p *procSampler) sample(int) (ProcUsage, bool) { return ProcUsage{}, false }

func (p *procSampler) sampleMany([]int, map[int][]int, *processCPUObservation) map[int]ProcUsage {
	return nil
}

func (s *ownedProcSampler) sampleOwned([]OwnedRoot, float64) (map[int]float64, bool) {
	return nil, false
}

func readCommandCPU(int, string, bool) (commandExit, error) {
	return commandExit{}, errors.New("command exit CPU unavailable")
}
