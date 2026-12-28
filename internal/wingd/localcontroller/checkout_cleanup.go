package localcontroller

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/source"
)

const (
	checkoutCleanupInterval = 10 * time.Minute
	checkoutCleanupBatch    = 100
	// safety: a process can outlive its run without a machine admission ticket, such as an early SkipIf check.
	checkoutCleanupAge = time.Hour
)

func (c *localController) runCheckoutCleanup(ctx context.Context, holdsRun func(string) bool) error {
	tick := time.NewTicker(checkoutCleanupInterval)
	defer tick.Stop()
	for {
		c.cleanCheckouts(ctx, holdsRun)
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

func (c *localController) cleanCheckouts(ctx context.Context, holdsRun func(string) bool) {
	removed, failures, err := c.removeFinishedCheckouts(ctx, holdsRun)
	switch {
	case err != nil && ctx.Err() == nil:
		slog.WarnContext(ctx, "run checkout cleanup incomplete", "runs", removed, "failures", failures, "first_error", err)
	case removed > 0:
		slog.InfoContext(ctx, "removed checkouts of finished runs", "runs", removed)
	}
}

func (c *localController) removeFinishedCheckouts(ctx context.Context, holdsRun func(string) bool) (removed, failures int, err error) {
	runs, err := os.OpenRoot(c.runsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	defer func() { err = errors.Join(err, runs.Close()) }()
	ids, err := source.RunsWithCheckouts(runs)
	if err != nil {
		return 0, 0, err
	}
	cutoff := time.Now().Add(-checkoutCleanupAge)
	// safety: only a run the store records as finished is removed, so a lost database makes no checkout look abandoned.
	finished, err := c.tenant.RunsFinishedBefore(ctx, ids, cutoff)
	if err != nil {
		return 0, 0, err
	}
	for _, id := range finished {
		if removed == checkoutCleanupBatch {
			break
		}
		if holdsRun(id) {
			continue
		}
		needed, removeErr := c.suppliesAnotherRun(ctx, id, cutoff)
		if needed {
			continue
		}
		if removeErr == nil {
			removeErr = source.RemoveRunCheckouts(ctx, runs, id)
		}
		if removeErr != nil && !errors.Is(removeErr, fs.ErrNotExist) {
			failures++
			if err == nil {
				err = fmt.Errorf("run %s: %w", id, removeErr)
			}
			continue
		}
		removed++
	}
	return removed, failures, err
}

// safety: a job can start another run from inside its own run's checkout, and that run works there in place after the
// first one finishes. File identity decides, because a recorded path can differ in case or go through a link.
func (c *localController) suppliesAnotherRun(ctx context.Context, id string, cutoff time.Time) (bool, error) {
	run, err := os.Stat(filepath.Join(c.runsDir, id))
	if err != nil {
		return false, err
	}
	// safety: a run whose request cannot be read may work in any checkout, so none is removed until it can be.
	sources, err := c.tenant.LocalCheckoutsInUseSince(ctx, cutoff)
	if err != nil {
		return false, fmt.Errorf("keep every checkout, since the sources in use are unknown: %w", err)
	}
	for _, path := range sources {
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			path = resolved
		}
		for ; path != filepath.Dir(path); path = filepath.Dir(path) {
			if info, err := os.Stat(path); err == nil && os.SameFile(info, run) {
				return true, nil
			}
		}
	}
	return false, nil
}
