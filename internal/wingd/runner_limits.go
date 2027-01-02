package wingd

import (
	"context"
	"fmt"
	"math"
	"strconv"

	"github.com/sparkwing-dev/sparkwing/internal/userconfig"
)

// RunnerLimits are the OS limits a supervised local runner, and every job it hosts,
// starts under. The zero value applies none.
type RunnerLimits struct {
	CPUCores    float64
	MemoryBytes uint64
	Nice        int
}

// LocalRunnerLimits derives runner limits from a machine budget that asks for
// enforcement, against the same capacity admission measures.
func LocalRunnerLimits(ctx context.Context, budget userconfig.Budget) (RunnerLimits, error) {
	if !budget.Enforcing() {
		return RunnerLimits{}, nil
	}
	stat, err := sampleHost(ctx)
	if err != nil {
		return RunnerLimits{}, fmt.Errorf("wingd: measure machine for runner limits: %w", err)
	}
	cores, memory, err := newContainerSensor("/").capacityLimits()
	if err != nil {
		return RunnerLimits{}, fmt.Errorf("wingd: measure machine for runner limits: %w", err)
	}
	if cores > 0 && cores < stat.TotalCores {
		stat.TotalCores = cores
	}
	if memory > 0 && memory < stat.TotalMemoryBytes {
		stat.TotalMemoryBytes = memory
	}
	limits := RunnerLimits{Nice: backgroundNice}
	if budget.Cores > 0 || budget.CoresFraction > 0 {
		limits.CPUCores = budget.CapCores(stat.TotalCores)
	}
	if budget.MemoryBytes > 0 || budget.MemoryFraction > 0 {
		limits.MemoryBytes = budget.CapMemory(stat.TotalMemoryBytes)
	}
	return limits, nil
}

func (l RunnerLimits) systemdArguments() []string {
	var args []string
	if l.CPUCores > 0 {
		percent := max(1, int64(math.Floor(l.CPUCores*100)))
		args = append(args, "--property=CPUQuota="+strconv.FormatInt(percent, 10)+"%")
	}
	if l.MemoryBytes > 0 {
		args = append(args, "--property=MemoryMax="+strconv.FormatUint(l.MemoryBytes, 10))
	}
	if l.Nice != 0 {
		args = append(args, "--nice="+strconv.Itoa(l.Nice))
	}
	return args
}
