package crons

import (
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/cronspec"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/pkg/pipelines"
)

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

func parsedOrNil(expr string) *cronspec.Schedule {
	schedule, err := cronspec.Parse(expr)
	if err != nil {
		return nil
	}
	return schedule
}
