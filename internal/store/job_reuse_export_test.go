package store

import (
	"context"
	"errors"
	"time"
)

// GetLatestProvenRunAtCommit keeps the job reuse tests compiling: no lookup of a run proven
// at a commit exists, so it refuses every call.
func (t *Tenant) GetLatestProvenRunAtCommit(context.Context, string, string, string, []string, time.Duration) (*Run, error) {
	return &Run{}, errors.New("looking up a run proven at this commit is not available in this version")
}
