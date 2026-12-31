package crons

import (
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/cronspec"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/pkg/pipelines"
)

// refuseBelowMinInterval reports the compute guard a schedule's cadence
// breaks, or nil when ShortestInterval found no gap below it. Gaps across
// midnight are sampled from upcoming days, so a rare shorter gap can pass. A
// ceiling of zero is unlimited, and an expression that resolves fewer than two
// instants is measured as no cadence at all.
func refuseBelowMinInterval(expr, tz string, ceilingSeconds int64) error {
	if expr == "" || ceilingSeconds <= 0 {
		return nil
	}
	schedule := parsedOrNil(expr)
	if schedule == nil {
		return nil
	}
	loc, err := (&pipelines.ScheduleTrigger{TZ: tz}).Location()
	if err != nil {
		return err
	}
	shortest, ok := schedule.ShortestInterval(time.Now(), loc)
	if !ok {
		return nil
	}
	seconds := int64(shortest.Seconds())
	if seconds >= ceilingSeconds {
		return nil
	}
	return &store.ComputeLimitError{
		Limit: store.ComputeLimitCronSeconds, Cap: ceilingSeconds,
		Observed: seconds, Scope: "schedule " + expr,
	}
}

// safety: an expression that does not parse is the cron layer's own failure,
// reported where the schedule is armed and evaluated rather than here.
func parsedOrNil(expr string) *cronspec.Schedule {
	schedule, err := cronspec.Parse(expr)
	if err != nil {
		return nil
	}
	return schedule
}
