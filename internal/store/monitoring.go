package store

import (
	"context"
	"database/sql"
	"time"
)

// RunTrend is the store-owned input to the controller's time buckets.
type RunTrend struct {
	RunID      string
	Pipeline   string
	Status     string
	CreatedAt  time.Time
	StartedAt  time.Time
	FinishedAt *time.Time
	Cached     bool
}

// perf: the expression bound matches the pipeline index and the null check excludes unstarted runs.
const runStartedSinceSQL = "COALESCE(started_at,0) >= ? AND started_at IS NOT NULL"

func runTrendsQuery(pipeline bool) string {
	const selectRuns = `
SELECT id, pipeline, status, created_at, started_at, finished_at
     , CASE
         WHEN EXISTS (SELECT 1 FROM nodes WHERE nodes.team = runs.team AND nodes.run_id = runs.id)
          AND NOT EXISTS (
                SELECT 1
                  FROM nodes
                 WHERE nodes.team = runs.team AND nodes.run_id = runs.id
                   AND COALESCE(nodes.outcome, '') <> 'memoized'
              )
         THEN 1 ELSE 0
       END AS all_cached
  FROM runs
 WHERE team = ?` + notRetiringSQL + ` AND `
	if pipeline {
		return selectRuns + runStartedSinceSQL + " AND pipeline = ? ORDER BY COALESCE(started_at,0) ASC"
	}
	return selectRuns + "started_at >= ? ORDER BY started_at ASC"
}

// ListRunTrends returns every run in the requested window and whether all of
// its jobs completed from memoized results.
func (t *Tenant) ListRunTrends(ctx context.Context, since time.Time, pipeline string) (_ []RunTrend, err error) {
	args := []any{string(t.team), since.UnixNano()}
	if pipeline != "" {
		args = append(args, pipeline)
	}
	rows, err := t.s.query(ctx, runTrendsQuery(pipeline != ""), args...)
	if err != nil {
		return nil, err
	}
	defer closeRowsInto(rows, &err)
	var out []RunTrend
	for rows.Next() {
		var trend RunTrend
		var created, started int64
		var finished sql.NullInt64
		var cached int64
		if err := rows.Scan(&trend.RunID, &trend.Pipeline, &trend.Status, &created, &started, &finished, &cached); err != nil {
			return nil, err
		}
		trend.CreatedAt = time.Unix(0, created)
		trend.StartedAt = time.Unix(0, started)
		trend.Cached = cached != 0
		if finished.Valid {
			at := time.Unix(0, finished.Int64)
			trend.FinishedAt = &at
		}
		out = append(out, trend)
	}
	return out, rows.Err()
}
