package limits

import "time"

const (
	// ScheduleCatchUpMin bounds minimum enabled catch-up, so a timer that fires a few seconds late never
	// reports a miss.
	ScheduleCatchUpMin time.Duration = 2 * time.Minute
	// ScheduleCatchUpMax bounds maximum catch-up. A longer window outlives the run bookkeeping the overlap
	// check reads.
	ScheduleCatchUpMax time.Duration = 24 * time.Hour
	// MaxSchedulesPerTeam bounds declared schedules across all repositories.
	MaxSchedulesPerTeam int = 50
)
