package cronspec

import (
	"fmt"
	"strings"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/limits"
)

// ParseCatchUp reads a catch-up window and refuses one outside
// [limits.ScheduleCatchUpMin, limits.ScheduleCatchUpMax].
func ParseCatchUp(value string) (time.Duration, error) {
	d, err := time.ParseDuration(value)
	if err != nil || !catchUpInBounds(d) {
		return 0, catchUpError(value)
	}
	return d, nil
}

func catchUpInBounds(d time.Duration) bool {
	return d >= limits.ScheduleCatchUpMin && d <= limits.ScheduleCatchUpMax
}

func catchUpError(value string) error {
	return fmt.Errorf("must be a duration between %s and %s, got %q",
		wholeUnits(limits.ScheduleCatchUpMin), wholeUnits(limits.ScheduleCatchUpMax), value)
}

func wholeUnits(d time.Duration) string {
	text := d.String()
	if strings.HasSuffix(text, "m0s") {
		text = strings.TrimSuffix(text, "0s")
	}
	if strings.HasSuffix(text, "h0m") {
		text = strings.TrimSuffix(text, "0m")
	}
	return text
}

// MaxMissed caps the backlog Decide counts.
const MaxMissed = 10000

// Decision is the outcome of evaluating a schedule at a tick.
type Decision struct {
	// Due is the latest due instant at or before now, and the cursor the
	// caller persists whether or not it fired. It is the zero time when
	// nothing came due.
	Due time.Time

	// Fire reports whether Due should run now.
	Fire bool

	// Missed counts the due instants in (cursor, now] that will not run:
	// everything before Due, plus Due itself when Fire is false. Counting
	// stops at MaxMissed, so a larger backlog reports exactly that.
	Missed int

	// LastMissed is the newest instant Missed covers, however large the
	// backlog, and the zero time when Missed is zero.
	LastMissed time.Time
}

// Decide evaluates one tick of s in loc. cursor is the last due instant already
// resolved - fired, skipped, or missed - and is the arming time for a schedule
// that has never been evaluated; every due instant in (cursor, now] is
// considered. The latest one fires when now.Sub(due) is within catchUp, which
// is raised to limits.ScheduleCatchUpMin when smaller. A cursor that already equals the latest
// due instant yields the zero Decision, so a tick never re-fires it.
//
// Whether a schedule is paused, and what to do about an overlapping run, are
// the caller's concerns.
func Decide(s *Schedule, loc *time.Location, cursor, now time.Time, catchUp time.Duration) Decision {
	if s == nil {
		return Decision{}
	}
	loc = zone(loc)
	catchUp = max(catchUp, limits.ScheduleCatchUpMin)
	due := s.previous(now, loc)
	if due.IsZero() || !due.After(cursor) {
		return Decision{}
	}
	d := Decision{Due: due, Fire: now.Sub(due) <= catchUp}
	for at := cursor; d.Missed < MaxMissed; {
		next := s.Next(at, loc)
		if next.IsZero() || !next.Before(due) {
			break
		}
		d.Missed++
		at = next
	}
	if d.Fire {
		if d.Missed > 0 {
			d.LastMissed = s.previous(due.Add(-time.Minute), loc)
		}
		return d
	}
	d.Missed = min(d.Missed+1, MaxMissed)
	d.LastMissed = due
	return d
}
