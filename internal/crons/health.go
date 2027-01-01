package crons

import (
	"fmt"
	"strings"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/crontimer"
	"github.com/sparkwing-dev/sparkwing/internal/store"
)

// tickStaleAfter is how long a host with an enabled timer may go without a
// tick before the tick counts as stale. It is three minutes because the timer
// fires every minute and a busy host may lose one.
const tickStaleAfter = 3 * time.Minute

type Health struct {
	Timer         crontimer.State `json:"timer"`
	LastTick      store.CronTick  `json:"last_tick"`
	TickStale     bool            `json:"tick_stale"`
	Schedules     int             `json:"schedules"`
	Armed         int             `json:"armed"`
	Paused        int             `json:"paused"`
	Undeclared    int             `json:"undeclared"`
	Locked        int             `json:"locked"`
	Following     int             `json:"following"`
	Ahead         int             `json:"ahead"`
	MissingBinary int             `json:"missing_binary"`
	StaleOverride int             `json:"stale_override"`
	Detail        string          `json:"detail"`
	Remedy        string          `json:"remedy,omitempty"`
}

func (h *Health) count(r Row) {
	switch r.State {
	case stateArmed:
		h.Armed++
	case statePaused:
		h.Paused++
	case stateUndeclared:
		h.Undeclared++
	}
	switch r.Lock.State {
	case lockFollows:
		h.Following++
	case lockAhead:
		h.Locked++
		h.Ahead++
	case lockMissing:
		h.Locked++
		h.MissingBinary++
	default:
		h.Locked++
	}
	if r.OverrideStale {
		h.StaleOverride++
	}
}

func (h Health) remedy() string {
	var parts []string
	if h.MissingBinary > 0 {
		parts = append(parts, fmt.Sprintf("%d pinned binary/binaries are gone", h.MissingBinary))
	}
	if h.Ahead > 0 {
		parts = append(parts, fmt.Sprintf("%d schedule(s) are pinned behind the checkout", h.Ahead))
	}
	if h.StaleOverride > 0 {
		parts = append(parts, fmt.Sprintf("%d override(s) were set against a declaration that has moved", h.StaleOverride))
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "; ") + "; re-run `sparkwing schedules install` to pin the checkout as it stands"
}

func roundDuration(d time.Duration) time.Duration {
	if d < 0 {
		return 0
	}
	if d < time.Minute {
		return d.Round(time.Second)
	}
	return d.Round(time.Minute)
}
