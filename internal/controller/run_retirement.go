package controller

import (
	"context"
	"errors"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/storage"
	"github.com/sparkwing-dev/sparkwing/internal/store"
)

// RunRetirementInterval is how long run retirement waits after a pass that left nothing to do. A pass that fills
// its batch runs again at once, so a backlog drains without an hourly ceiling.
const RunRetirementInterval = time.Minute

// safety: one pass marks and advances at most this many runs, so the worker returns to its caller often enough
// to notice cancellation and lets other writers in between its short transactions.
const runRetirementBatch = 100

const runRetirementLoggedIDs = 20

// safety: runRetirementPassBudget is how long one pass may keep starting retirement steps.
const runRetirementPassBudget = 250 * time.Millisecond

// RetireRuns marks runs past the retention age and advances every marked run to deletion, one short transaction
// at a time. It reports whether more work is waiting, so the caller can run it again without a pause.
func (s *Server) RetireRuns(ctx context.Context) bool {
	logs, err := s.retirementLogDeleter()
	if err != nil {
		s.logger.Error("run retention cannot delete log objects", "err", err)
		return false
	}
	more, caughtUp := s.drainRetirements(ctx, logs)
	if !caughtUp {
		return more
	}
	// safety: new runs are marked only once draining has stepped every due run, and the store caps how many stay
	// marked, so runs whose deletes keep failing stop further marks instead of making more runs unavailable.
	marked, err := s.operator.MarkExpiredRuns(ctx, runRetirementBatch)
	if err != nil {
		s.logger.Error("run retention marking failed", "err", err)
		return more
	}
	if len(marked) > 0 {
		s.logger.Info("marked runs for deletion by retention", append([]any{"runs", len(marked), "reason", marked[0].Reason}, retirementSpan(marked)...)...)
	}
	return more || len(marked) > 0
}

// safety: drainRetirements steps each due marked run once and starts its budget only when draining starts, so
// marking never eats deletion's time. It always takes the first step, and reports whether more work is ready and
// whether it stepped every due run.
func (s *Server) drainRetirements(ctx context.Context, logs blob.LogObjectDeleter) (more, caughtUp bool) {
	pending, err := s.operator.PendingRetirements(ctx, runRetirementBatch)
	if err != nil {
		s.logger.Error("run retention listing failed", "err", err)
		return false, false
	}
	now := s.retirementClock
	if now == nil {
		now = time.Now
	}
	began := now()
	var retired []store.RunRetirement
	var objects, waiting, stepped, advanced int
	var released int64
	for _, run := range pending {
		if ctx.Err() != nil || (stepped > 0 && now().Sub(began) > runRetirementPassBudget) {
			break
		}
		stepped++
		progress, err := s.retireRunStep(ctx, run, logs)
		objects += progress.LogObjects
		switch {
		case err != nil:
			s.logger.Warn("run retention step failed; the run stays marked and is retried after a backoff", "team", run.Team, "run", run.RunID, "err", err)
		case progress.Done:
			retired = append(retired, run)
			released += progress.ReleasedBytes
		case progress.Waiting:
			waiting++
		case !progress.Busy:
			advanced++
		}
	}
	if len(retired) > 0 || objects > 0 || waiting > 0 {
		s.logger.Info("deleted runs by retention", append([]any{
			"runs", len(retired), "log_objects", objects,
			"released_event_bytes", released, "waiting_on_log_uploads", waiting,
		}, retirementSpan(retired)...)...)
	}
	caughtUp = stepped == len(pending) && len(pending) < runRetirementBatch
	return !caughtUp || advanced > 0, caughtUp
}

// safety: retirementSpan names the oldest and newest run of a batch by finish time, and up to a fixed number of run
// IDs, so the log shows what a pass touched without one line per run.
func retirementSpan(runs []store.RunRetirement) []any {
	if len(runs) == 0 {
		return nil
	}
	oldest, newest := runs[0], runs[0]
	ids := make([]string, 0, min(len(runs), runRetirementLoggedIDs))
	for _, run := range runs {
		if run.FinishedAt.Before(oldest.FinishedAt) {
			oldest = run
		}
		if run.FinishedAt.After(newest.FinishedAt) {
			newest = run
		}
		if len(ids) < runRetirementLoggedIDs {
			ids = append(ids, run.RunID)
		}
	}
	return []any{
		"oldest_run", oldest.RunID, "oldest_finished", oldest.FinishedAt.UTC(),
		"newest_run", newest.RunID, "newest_finished", newest.FinishedAt.UTC(), "run_ids", ids,
	}
}

func (s *Server) retireRunStep(ctx context.Context, run store.RunRetirement, logs blob.LogObjectDeleter) (store.RetirementProgress, error) {
	if err := s.removeRetiredRunDir(run.RunID); err != nil {
		return store.RetirementProgress{}, errors.Join(err, s.operator.DeferRetirement(ctx, run))
	}
	return s.operator.RetireRun(ctx, run, logs)
}

// safety: a backend that stores logs but cannot delete them one object at a time would leave objects behind
// uncounted, so retirement refuses to run rather than forget them.
func (s *Server) retirementLogDeleter() (blob.LogObjectDeleter, error) {
	if s.dataController == nil || s.dataController.Objects == nil {
		return nil, nil
	}
	logs, ok := s.dataController.Objects.(blob.LogObjectDeleter)
	if !ok {
		return nil, errors.New("data backend cannot delete log objects")
	}
	return logs, nil
}

func (s *Server) removeRetiredRunDir(id string) error {
	if s.dashboard == nil || !s.dashboard.Local || s.dashboard.Paths.Root == "" {
		return nil
	}
	if err := storage.SafeSegment(id); err != nil {
		return nil //nolint:nilerr // An id that is not a safe path segment names no local run directory.
	}
	return removeLocalRunDir(s.dashboard.Paths.RunsDir(), id)
}

func (s *Server) runRunRetirement(ctx context.Context, interval time.Duration) {
	for ctx.Err() == nil {
		if s.RetireRuns(ctx) {
			continue
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
