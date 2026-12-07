package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
)

// RunPageQuery bounds a run page by number and narrows it with filters SQL can test.
// Each filter keeps at least every run whose persisted request carries the value, so
// the caller's own match over the returned views stays the final authority.
type RunPageQuery struct {
	// After is an exclusive and Through an inclusive bound on the run number.
	After, Through int64
	Limit          int

	// Each positive list keeps a run carrying any of its values; each Exclude list drops
	// a run carrying any of its values.
	Pipelines, ExcludePipelines []string
	Statuses, ExcludeStatuses   []string
	Branches, ExcludeBranches   []string
	// SHAPrefixes keep a run whose git SHA starts with any of them, ignoring case.
	SHAPrefixes []string
	// Repos and ExcludeRepos compare the repository key and display name.
	Repos, ExcludeRepos []string
	ParentRunID         string
	RootOnly            bool
	// The time bounds are inclusive; a set bound excludes a run without that time.
	StartedAfter, StartedBefore, FinishedAfter, FinishedBefore time.Time
}

// RunViewPage is one page of runs the caller may read, newest first.
type RunViewPage = runPage[RunView]

type runPage[T any] struct {
	Views []T
	// More reports that another matching run lies below the last view.
	More bool
	// Newest is the highest run number in the queried range, whether or not it matches; 0 when the range is empty.
	Newest int64
}

// perf: one snapshot reads at most this many runs, as the unfiltered walk always has, so a walk yields the store.
const runPageBatch = 100

// ListRunPage reads up to q.Limit runs, newest first, that match accepts and the caller may read.
// Only team-wide reads are served: the id query is scoped to the caller's team.
func (t *Tenant) ListRunPage(ctx context.Context, a capability.Authorized, q RunPageQuery, match func(RunView) bool) (RunViewPage, error) {
	return listRunPage(ctx, t, a, q, match, readRunViewsBatch)
}

type numberedRun interface{ runNumber() int64 }

func (v RunView) runNumber() int64 { return v.Snapshot.Run.Number }

type runBatchReader[T numberedRun] func(context.Context, *storeTx, Team, RunPageQuery, string, []any) ([]T, error)

func listRunPage[T numberedRun](ctx context.Context, t *Tenant, a capability.Authorized, q RunPageQuery, match func(T) bool, read runBatchReader[T]) (runPage[T], error) {
	if q.After < 0 || q.Through < q.After || q.Limit < 1 {
		return runPage[T]{}, fmt.Errorf("run page requires ordered nonnegative bounds and a positive limit")
	}
	scope := a.Target
	if a.Access.Binding != capability.BindNone || a.Principal.Capability.Binding.Kind != capability.BindingNone || scope.Team != string(t.team) || scope.RunID != "" || scope.NodeID != "" {
		return runPage[T]{}, bindingRefusal()
	}
	where, args := runPageWhere(t.s.dialect, q)
	var page runPage[T]
	for through, done := q.Through, false; !done && through > q.After; {
		var err error
		through, done, err = readRunPageBatch(ctx, t, a, q, where, args, through, match, read, &page)
		if err != nil {
			return runPage[T]{}, err
		}
	}
	return page, nil
}

// safety: each batch checks the caller's authority and reads its runs in one snapshot, then releases the connection,
// so a long walk neither holds the store nor admits a row after a revocation commits. With the rule BindNone and an
// unbound capability of this team, the team check is the whole binding check for any run this team's query returns.
func readRunPageBatch[T numberedRun](ctx context.Context, t *Tenant, a capability.Authorized, q RunPageQuery, where string, args []any, through int64, match func(T) bool, read runBatchReader[T], page *runPage[T]) (int64, bool, error) {
	tx, err := t.s.beginSnapshotReadTx(ctx)
	if err != nil {
		return through, true, err
	}
	defer rollbackOrLog(tx) //nolint:contextcheck // Rollback uses the context captured by beginTx.
	tx.listing = true
	if err := tx.CheckBinding(ctx, a.Principal, a.Access.Binding, a.Target); err != nil {
		return through, true, err
	}
	if through == q.Through {
		var newest sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT MAX(number) FROM runs WHERE team=? AND number>? AND number<=?`, t.team, q.After, through).Scan(&newest); err != nil {
			return through, true, err
		}
		page.Newest = newest.Int64
	}
	want := min(runPageBatch, q.Limit+1-len(page.Views))
	views, err := read(ctx, tx, t.team, q, where, append(append([]any{t.team, q.After, through}, args...), want))
	if err != nil {
		return through, true, err
	}
	for _, view := range views {
		through = view.runNumber() - 1
		if !match(view) {
			continue
		}
		if len(page.Views) == q.Limit {
			page.More = true
			return through, true, tx.Commit() //nolint:contextcheck // Commit uses the context captured by beginTx.
		}
		page.Views = append(page.Views, view)
	}
	return through, len(views) < want, tx.Commit() //nolint:contextcheck // Commit uses the context captured by beginTx.
}

// perf: idx_runs_list_filter tests status, SHA, parent and time filters from the entry, reading a row only for a
// match; without statistics SQLite 3.53 prefers the narrower (team,number) key, which reads every row, so SQLite names
// it. Pipeline, branch and repository filters have their own indexes, and an unfiltered page reads only its own rows,
// so neither is hinted.
func runPageQuerySQL(dialect Dialect, q RunPageQuery, where, columns string) string {
	if dialect == DialectSQLite && runListIndexServes(q) {
		return `SELECT ` + columns + ` FROM runs INDEXED BY idx_runs_list_filter WHERE team=? AND number>? AND number<=?` + where + notRetiringSQL + ` ORDER BY number DESC LIMIT ?`
	}
	return `SELECT ` + columns + ` FROM runs WHERE team=? AND number>? AND number<=?` + where + notRetiringSQL + ` ORDER BY number DESC LIMIT ?`
}

func runListIndexServes(q RunPageQuery) bool {
	if len(q.Pipelines)+len(q.ExcludePipelines)+len(q.Branches)+len(q.ExcludeBranches)+len(q.Repos)+len(q.ExcludeRepos) > 0 {
		return false
	}
	return len(q.Statuses) > 0 || len(q.ExcludeStatuses) > 0 || len(q.SHAPrefixes) > 0 || q.ParentRunID != "" || q.RootOnly ||
		!q.StartedAfter.IsZero() || !q.StartedBefore.IsZero() || !q.FinishedAfter.IsZero() || !q.FinishedBefore.IsZero()
}

func readRunViewsBatch(ctx context.Context, tx *storeTx, team Team, q RunPageQuery, where string, args []any) ([]RunView, error) {
	rows, err := tx.queryContext(ctx, runPageQuerySQL(tx.dialect, q, where, "id"), args...)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		ids = append(ids, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	views := make([]RunView, 0, len(ids))
	for _, id := range ids {
		view, err := readRunViewTx(ctx, tx, team, id)
		if err != nil {
			return nil, err
		}
		views = append(views, view)
	}
	return views, nil
}

// safety: each clause keeps a superset of what a Go comparison on the decoded run keeps.
// safety: a list longer than this stays out of the SQL and only the caller's match applies it, so no selection can
// exceed SQLite's or PostgreSQL's bound-parameter limit; a repository value binds twice, and six lists stay far below
// SQLite's 32,766.
const runPageMaxPushedValues = 1000

func runPageWhere(dialect Dialect, q RunPageQuery) (string, []any) {
	var clauses []sqlClause
	in := func(col, op string, values []string) {
		if len(values) > 0 && len(values) <= runPageMaxPushedValues {
			clauses = append(clauses, sqlClause{col + " " + op + " (" + placeholders(len(values)) + ")", stringsToAny(values)})
		}
	}
	in("pipeline", "IN", q.Pipelines)
	in("pipeline", "NOT IN", q.ExcludePipelines)
	in("status", "IN", q.Statuses)
	in("status", "NOT IN", q.ExcludeStatuses)
	in("git_branch", "IN", q.Branches)
	in("git_branch", "NOT IN", q.ExcludeBranches)
	if clause, ok := runPageSHAClause(dialect, q.SHAPrefixes); ok {
		clauses = append(clauses, clause)
	}
	// safety: the run view shows a sanitized repository display, which equals the stored one
	// unless it holds a character the sanitizer rewrites; such a row stays a candidate.
	rewritten := "(repo_display LIKE '%@%' OR repo_display LIKE '%?%' OR repo_display LIKE '%#%' OR repo_display LIKE '%://%')"
	if len(q.Repos) > 0 && len(q.Repos) <= runPageMaxPushedValues {
		marks := placeholders(len(q.Repos))
		clauses = append(clauses, sqlClause{"(repo_key IN (" + marks + ") OR repo_display IN (" + marks + ") OR " + rewritten + ")", append(stringsToAny(q.Repos), stringsToAny(q.Repos)...)})
	}
	if len(q.ExcludeRepos) > 0 && len(q.ExcludeRepos) <= runPageMaxPushedValues {
		marks := placeholders(len(q.ExcludeRepos))
		clauses = append(clauses, sqlClause{"(repo_key NOT IN (" + marks + ") AND (repo_display NOT IN (" + marks + ") OR " + rewritten + "))", append(stringsToAny(q.ExcludeRepos), stringsToAny(q.ExcludeRepos)...)})
	}
	if q.ParentRunID != "" {
		clauses = append(clauses, sqlClause{"parent_run_id = ?", []any{q.ParentRunID}})
	} else if q.RootOnly {
		clauses = append(clauses, sqlClause{"(parent_run_id IS NULL OR parent_run_id = '')", nil})
	}
	clauses = append(clauses, runPageTimeClauses("started_at", q.StartedAfter, q.StartedBefore)...)
	clauses = append(clauses, runPageTimeClauses("finished_at", q.FinishedAfter, q.FinishedBefore)...)
	var where strings.Builder
	var args []any
	for _, c := range clauses {
		where.WriteString(" AND ")
		where.WriteString(c.sql)
		args = append(args, c.args...)
	}
	return where.String(), args
}

// safety: folds ASCII letters only, the same on both dialects. A SHA holding any other character
// stays a candidate, because Unicode folding can map it to ASCII.
func runPageSHAClause(dialect Dialect, prefixes []string) (sqlClause, bool) {
	if len(prefixes) == 0 || len(prefixes) > runPageMaxPushedValues {
		return sqlClause{}, false
	}
	parts := make([]string, 0, len(prefixes)+1)
	var args []any
	for _, prefix := range prefixes {
		prefix = strings.ToLower(prefix)
		if prefix == "" || strings.IndexFunc(prefix, func(r rune) bool { return r >= utf8.RuneSelf }) >= 0 {
			return sqlClause{}, false
		}
		parts = append(parts, "SUBSTR("+asciiLowerSQL(dialect, "git_sha")+", 1, ?) = ?")
		args = append(args, len(prefix), prefix)
	}
	nonASCII := "LENGTH(git_sha) <> LENGTH(CAST(git_sha AS BLOB))"
	if dialect == DialectPostgres {
		nonASCII = "LENGTH(git_sha) <> OCTET_LENGTH(git_sha)"
	}
	parts = append(parts, nonASCII)
	return sqlClause{"(" + strings.Join(parts, " OR ") + ")", args}, true
}

func runPageTimeClauses(col string, after, before time.Time) []sqlClause {
	var out []sqlClause
	if !after.IsZero() {
		out = append(out, sqlClause{col + " >= ?", []any{clampUnixNano(after)}})
	}
	if !before.IsZero() {
		out = append(out, sqlClause{col + " <= ?", []any{clampUnixNano(before)}})
	}
	return out
}

// safety: saturates instead of overflowing, so a bound outside the stored range still keeps every
// run a Go comparison keeps.
func clampUnixNano(at time.Time) int64 {
	switch {
	case at.Before(time.Unix(0, math.MinInt64)):
		return math.MinInt64
	case at.After(time.Unix(0, math.MaxInt64)):
		return math.MaxInt64
	}
	return at.UnixNano()
}
