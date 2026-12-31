//go:build windows

package sessionledger

import (
	"context"
	"errors"
	"fmt"

	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
)

type platformProbe struct{}

func (platformProbe) OwnerAlive(rec Record) (bool, error) {
	birth, err := procgroup.LiveProcessBirth(rec.OwnerPID)
	if errors.Is(err, procgroup.ErrProcessAbsent) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return birth == rec.OwnerBirth, nil
}

func (platformProbe) Terminate(_ context.Context, h Handle) error {
	if h.Kind != "job" || h.JobName == "" {
		return fmt.Errorf("%w: handle kind %q with job name %q is not a Windows job", errUnusableHandle, h.Kind, h.JobName)
	}
	return procgroup.TerminateJobByName(h.JobName)
}
