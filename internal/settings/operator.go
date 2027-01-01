package settings

import (
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

func pointer[T any](value T) *T { return &value }

// Ceilings bounds a run by the operator's owner limit, or by the shipped
// deadline when owner is unset, and by the fixed retry and memo limits.
func Ceilings(owner runspec.Setting[time.Duration]) runspec.Ceilings {
	if !owner.Set {
		owner = declaration(limits.RunDeadline, runspec.SettingOrigin{Layer: runspec.LayerDefault, Key: "operator.owner_execution"})
	}
	return runspec.Ceilings{
		OwnerExecutionTimeout: owner,
		Retry:                 declaration(limits.MaxRetries, runspec.SettingOrigin{Layer: runspec.LayerDefault, Key: "job.retry"}),
		MemoTTL:               declaration(limits.MemoMaxTTL, runspec.SettingOrigin{Layer: runspec.LayerDefault, Key: "job.memo_ttl"}),
	}
}
