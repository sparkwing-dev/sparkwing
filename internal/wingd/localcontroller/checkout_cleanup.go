package localcontroller

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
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
	removed, failures, size, err := c.removeFinishedCheckouts(ctx, holdsRun)
	switch {
	case ctx.Err() != nil && removed == 0:
	case err != nil:
		slog.WarnContext(ctx, "run checkout cleanup incomplete", "runs", removed, "bytes", size, "failures", failures, "err", err)
	case removed > 0:
		slog.InfoContext(ctx, "removed checkouts of finished runs", "runs", removed, "bytes", size, "failures", failures)
	}
}

func (c *localController) removeFinishedCheckouts(ctx context.Context, holdsRun func(string) bool) (removed, failures int, size int64, err error) {
	runs, err := os.OpenRoot(c.runsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, 0, 0, nil
	}
	if err != nil {
		return 0, 0, 0, err
	}
	defer func() { err = errors.Join(err, runs.Close()) }()
	ids, err := source.RunsWithCheckouts(runs)
	if err != nil {
		return 0, 0, 0, err
	}
	// safety: only a run the store records as finished is removed, so a lost database makes no checkout look abandoned.
	finished, err := c.tenant.RunsFinishedBefore(ctx, ids, time.Now().Add(-checkoutCleanupAge))
	if err != nil {
		return 0, 0, 0, err
	}
	for _, id := range finished {
		if ctx.Err() != nil || removed == checkoutCleanupBatch {
			break
		}
		if holdsRun(id) {
			continue
		}
		bytes, removeErr := source.RemoveRunCheckouts(runs, id)
		size += bytes
		if removeErr != nil {
			failures++
			err = errors.Join(err, removeErr)
			continue
		}
		removed++
	}
	return removed, failures, size, err
}
