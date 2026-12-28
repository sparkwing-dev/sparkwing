package localcontroller

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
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
	if err != nil || len(finished) == 0 {
		return 0, 0, err
	}
	sources, err := c.tenant.LocalCheckoutsInUseSince(ctx, cutoff)
	if err != nil {
		return 0, 0, err
	}
	nested := runsContaining(c.runsDir, sources)
	for _, id := range finished {
		if removed == checkoutCleanupBatch {
			break
		}
		if nested[id] || holdsRun(id) {
			continue
		}
		if removeErr := source.RemoveRunCheckouts(ctx, runs, id); removeErr != nil {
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
// first one finishes.
func runsContaining(runsDir string, sources []string) map[string]bool {
	resolve := func(path string) string {
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			return resolved
		}
		return path
	}
	root := resolve(runsDir)
	runs := make(map[string]bool)
	for _, path := range sources {
		if relative, err := filepath.Rel(root, resolve(path)); err == nil && filepath.IsLocal(relative) {
			run, _, _ := strings.Cut(filepath.ToSlash(relative), "/")
			runs[run] = true
		}
	}
	return runs
}
