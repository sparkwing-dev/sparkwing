package controllerwire

import (
	"context"
	"time"
)

// RunPruner selects runs through public observations and acknowledges authorized deletion.
type RunPruner interface {
	RunReader
	DeleteRun(context.Context, string) error
}

// RunPin reports whether a person has asked retention to keep a run.
type RunPin struct {
	RunID    string    `json:"run_id"`
	Pinned   bool      `json:"pinned"`
	PinnedBy string    `json:"pinned_by,omitempty"`
	PinnedAt time.Time `json:"pinned_at,omitzero"`
}

// RunPinner pins and unpins runs.
type RunPinner interface {
	PinRun(context.Context, string, bool) (RunPin, error)
}
