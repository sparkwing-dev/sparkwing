package admission

import (
	"maps"
	"reflect"
	"time"
)

// Mode selects how host-capacity admission decisions are made. Semaphore
// claims remain deterministic in every mode.
type Mode string

const (
	ModeOff    Mode = "off"
	ModeAuto   Mode = "auto"
	ModeCustom Mode = "custom"
)

// WorkloadClass describes how quickly a waiting request should regain its
// reserved capacity. It is separate from Priority, which is an explicit
// operator ordering override.
type WorkloadClass string

const (
	ClassCritical    WorkloadClass = "critical"
	ClassInteractive WorkloadClass = "interactive"
	classNormal      WorkloadClass = "normal"
	classBatch       WorkloadClass = "batch"
)

// SchedulingPolicy controls queue order, duration-aware backfill and the burst
// lane. A ledger given the zero value schedules with [AutoPolicy].
type SchedulingPolicy struct {
	BackfillDelay map[WorkloadClass]time.Duration
	ClassWeight   map[WorkloadClass]int
	// AgingEvery raises a waiter's class score by one after this many newer
	// arrivals. Zero disables class-weighted ordering.
	AgingEvery uint64
	// PriorityAgingAfter lets a waiter that has seen this many newer arrivals go ahead of every higher priority.
	// Zero keeps priority strict.
	PriorityAgingAfter uint64
	// PreferEarlierRun records the equal-score tie breaker in persisted queues.
	// Prior releases stored job arrival order and restore with the zero value.
	PreferEarlierRun bool
	Burst            BurstPolicy
}

// BurstPolicy bounds the single CPU-only lane for well-profiled
// work. Memory and semaphores never burst.
type BurstPolicy struct {
	MaxCores   float64
	MaxP99     time.Duration
	MinSamples int
}

// AutoPolicy favors short interactive work while placing a finite bound on
// how much measured work may pass an older waiter.
func AutoPolicy() SchedulingPolicy {
	return SchedulingPolicy{BackfillDelay: map[WorkloadClass]time.Duration{
		ClassCritical:    0,
		ClassInteractive: 2 * time.Second,
		classNormal:      10 * time.Second,
		classBatch:       30 * time.Second,
	}, ClassWeight: map[WorkloadClass]int{
		ClassCritical:    12,
		ClassInteractive: 8,
		classNormal:      4,
		classBatch:       0,
	}, AgingEvery: 4, PriorityAgingAfter: 64, PreferEarlierRun: true, Burst: BurstPolicy{MaxCores: 1, MaxP99: 30 * time.Second, MinSamples: 3}}
}

func normalizeClass(class WorkloadClass) WorkloadClass {
	switch class {
	case ClassCritical, ClassInteractive, classNormal, classBatch:
		return class
	default:
		return classNormal
	}
}

// NormalizeWorkloadClass maps an empty or unknown wire value to normal work.
func NormalizeWorkloadClass(class WorkloadClass) WorkloadClass {
	return normalizeClass(class)
}

func (p SchedulingPolicy) backfillDelayMS(class WorkloadClass) int64 {
	return p.BackfillDelay[normalizeClass(class)].Milliseconds()
}

func cloneSchedulingPolicy(p SchedulingPolicy) SchedulingPolicy {
	clone := p
	clone.BackfillDelay = maps.Clone(p.BackfillDelay)
	clone.ClassWeight = maps.Clone(p.ClassWeight)
	return clone
}

func (p SchedulingPolicy) orAuto() SchedulingPolicy {
	if reflect.ValueOf(p).IsZero() {
		return AutoPolicy()
	}
	return p
}
