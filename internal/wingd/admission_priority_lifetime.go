package wingd

import (
	"context"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

const localPrioritySweepInterval = time.Minute

type localRunPriorityStore interface {
	LiveRunIDs(context.Context, []string) (map[string]bool, error)
}

func (d *Daemon) knownLocalPriorityRun(ctx context.Context, id string) (bool, error) {
	runs, ok := d.cfg.Runs.(localRunPriorityStore)
	if !ok || id == "" || wingwire.RunID(id).Remote() {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, limits.HeartbeatTimeout)
	defer cancel()
	live, err := runs.LiveRunIDs(ctx, []string{id})
	return live[id], err
}

func (d *Daemon) sweepLocalRunPriorities(ctx context.Context) error {
	runs, ok := d.cfg.Runs.(localRunPriorityStore)
	if !ok {
		return nil
	}

	d.mu.Lock()
	ids := d.ledger.RetainedRunIDs()
	d.mu.Unlock()
	if len(ids) == 0 {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, limits.HeartbeatTimeout)
	defer cancel()
	live, err := runs.LiveRunIDs(ctx, ids)
	if err != nil {
		return err
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	changed := false
	for _, id := range ids {
		if !live[id] && d.ledger.ForgetRunPriority(id) {
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return d.commitAdmissionLocked()
}
