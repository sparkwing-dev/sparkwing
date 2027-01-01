package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

// GetLatestRun returns t's newest run for pipeline matching statuses within
// maxAge. Runs need verified default-branch provenance unless fromAnyRun is true.
// When readerRunID names a run of the same pipeline, only runs of the reader's
// repository count. Optional repositories further restrict exact repository displays.
// Returns ErrNotFound on miss.
func (t *Tenant) GetLatestRun(ctx context.Context, pipeline string, statuses []string, maxAge time.Duration, fromAnyRun bool, readerRunID string, repositories ...string) (*Run, error) {
	if t.team == "" {
		return nil, ErrNoTeam
	}
	// safety: repositories in one team can share a pipeline name, so a pipeline's
	// own last run, such as the staging pass a promotion relies on, must be this repository's.
	// safety: a run retention is deleting may already have lost the outputs a reader would come for.
	query := `SELECT team,id FROM runs WHERE team=? AND pipeline=? AND NOT EXISTS (SELECT 1 FROM runs reader WHERE reader.team=runs.team AND reader.id=? AND reader.pipeline=runs.pipeline AND reader.repo_key<>runs.repo_key)` + notRetiringSQL
	args := []any{t.team, pipeline, readerRunID}
	query, args = restrictLatestRepositories(query, args, repositories)
	return t.s.getLatestRun(ctx, query, args, pipeline, statuses, maxAge, fromAnyRun)
}

func restrictLatestRepositories(query string, args []any, repositories []string) (string, []any) {
	if len(repositories) == 0 {
		return query, args
	}
	query += " AND repo_display IN (" + strings.TrimSuffix(strings.Repeat("?,", len(repositories)), ",") + ")"
	for _, repository := range repositories {
		args = append(args, repository)
	}
	return query, args
}

type latestRunSelection uint8

const (
	latestRunObservation latestRunSelection = iota
	latestPipelineObservations
	latestReferencePin
)

// safety: authorization filters apply before ranking. Reference pins retain their
// finish-time policy because replacing a pin changes existing blob access.
func latestRunQuery(query string, selection latestRunSelection) string {
	const order = "COALESCE(started_at,created_at) DESC,number DESC,id DESC"
	switch selection {
	case latestReferencePin:
		return `WITH candidates AS (` + query + `) SELECT team,id FROM candidates ORDER BY finished_at DESC,current_pin DESC LIMIT 1`
	case latestPipelineObservations:
		return `SELECT team,id FROM (
            SELECT team,id,pipeline,COALESCE(started_at,created_at) AS activity_at,
                   ROW_NUMBER() OVER (PARTITION BY team,pipeline ORDER BY ` + order + `) AS latest_rank
            FROM runs WHERE team=? AND (team,id) IN (` + query + `)
        ) latest WHERE latest_rank=1 ORDER BY activity_at DESC,pipeline`
	default:
		return query + " ORDER BY " + order + " LIMIT 1"
	}
}

func advanceLatestSuccessPinTx(ctx context.Context, tx *storeTx, team Team, row RunRow, finished time.Time) error {
	if row.Request.Request.Mode == runspec.IntakePublish {
		return nil
	}
	query := latestRunQuery(`SELECT CAST(? AS TEXT) AS team,CAST(? AS TEXT) AS id,CAST(? AS BIGINT) AS finished_at,0 AS current_pin
        UNION ALL SELECT team,run_id AS id,finished_at,1 AS current_pin FROM pipeline_success_pins WHERE team=? AND pipeline=?`, latestReferencePin)
	var selectedTeam Team
	var selected string
	if err := tx.QueryRowContext(ctx, query, team, row.ID, finished.UnixNano(), team, row.Pipeline).Scan(&selectedTeam, &selected); err != nil {
		return err
	}
	if selected != row.ID {
		return nil
	}
	_, err := tx.execContext(ctx, `INSERT INTO pipeline_success_pins(team,pipeline,run_id,finished_at) VALUES (?,?,?,?) ON CONFLICT(team,pipeline) DO UPDATE SET run_id=excluded.run_id,finished_at=excluded.finished_at WHERE pipeline_success_pins.finished_at<excluded.finished_at`, team, row.Pipeline, row.ID, finished.UnixNano())
	return err
}

func latestSuccessPinnedRunTx(ctx context.Context, tx *storeTx, team Team, pipeline string) (string, error) {
	const query = "SELECT run_id FROM pipeline_success_pins WHERE team=? AND pipeline=?"
	var selected string
	err := tx.QueryRowContext(ctx, query, team, pipeline).Scan(&selected)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return selected, err
}

func (s *Store) getLatestRun(ctx context.Context, query string, args []any, pipeline string, statuses []string, maxAge time.Duration, fromAnyRun bool) (*Run, error) {
	if pipeline == "" {
		return nil, errors.New("GetLatestRun: pipeline is required")
	}
	tx, err := s.beginSnapshotReadTx(ctx)
	if err != nil {
		return nil, err
	}
	defer rollbackOrLog(tx)
	q := claimSQL{dialect: s.dialect}
	if !fromAnyRun {
		query += " AND intake_mode<>'publish' AND " + q.defaultBranchWork(q.at(q.blob("request_json"), "provenance"))
	}
	if len(statuses) > 0 {
		placeholders := make([]string, len(statuses))
		for i, status := range statuses {
			placeholders[i] = "?"
			args = append(args, status)
		}
		query += " AND status IN (" + strings.Join(placeholders, ",") + ")"
	}
	if maxAge > 0 {
		query += " AND COALESCE(finished_at,started_at,created_at)>=?"
		args = append(args, tx.now(ctx).Add(-maxAge).UnixNano())
	}
	var team Team
	var id string
	err = tx.QueryRowContext(ctx, latestRunQuery(query, latestRunObservation), args...).Scan(&team, &id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFound("pipeline run", pipeline)
	}
	if err != nil {
		return nil, err
	}
	row, err := readRunTx(ctx, tx, team, id)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return latestRunPresentation(row), nil
}

func latestRunPresentation(row RunRow) *Run {
	display := row.Display()
	args := display.RequestedArgs
	if row.Spec != nil {
		args = display.Args
	}
	run := &Run{PlanSnapshot: row.Plan, RunSummary: runstate.RunSummary{ID: row.ID, Pipeline: row.Pipeline, Status: string(row.State), CreatedAt: row.CreatedAt, StartedAt: row.CreatedAt, FinishedAt: row.FinishedAt, TriggerSource: string(row.Request.Request.Origin), GitBranch: display.Git.Ref, GitSHA: display.Git.SHA, DeclaredRepo: display.Git.Repository.Display, Args: args, ParentRunID: row.Lineage.ParentRunID, RetryOf: row.Lineage.RetryOf, RepoInherited: row.Request.Request.Lineage.RepoInherited, Invocation: map[string]any{"args": args, InvocationSecretArgsKey: display.SecretArgs, "reproducer": display.Reproducer}}}
	if row.StartedAt != nil {
		run.StartedAt = *row.StartedAt
	}
	return run
}
