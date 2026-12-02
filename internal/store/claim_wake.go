package store

import (
	"context"
	"database/sql"
	"slices"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
)

type claimWakeKey struct{}

type claimWakeDeadline struct {
	searched time.Time
	sampled  time.Time
	until    time.Time
	next     time.Time
}

func claimWakeFrom(ctx context.Context) *claimWakeDeadline {
	wake, _ := ctx.Value(claimWakeKey{}).(*claimWakeDeadline)
	return wake
}

func noteClaimWake(ctx context.Context, at time.Time) {
	if wake := claimWakeFrom(ctx); wake != nil && at.After(wake.searched) && at.Before(wake.until) && (wake.next.IsZero() || at.Before(wake.next)) {
		wake.next = at
	}
}

func scanClaimWake(ctx context.Context, row rowScanner) error {
	var ns sql.NullInt64
	if err := row.Scan(&ns); err != nil {
		return err
	}
	if ns.Valid {
		noteClaimWake(ctx, time.Unix(0, ns.Int64))
	}
	return nil
}

// perf: claimQueueDeadlineSQL reads just the pending timed subset through the normal
// claim eligibility predicate. One statement covers both ready times and group waits.
func claimQueueDeadlineSQL(template *claimSQL, demand UnitDemand, until time.Time) (string, []any, error) {
	kinds := slices.DeleteFunc(slices.Clone(template.kinds), func(kind capability.UnitKind) bool {
		return kind == capability.UnitEval
	})
	if len(kinds) == 0 {
		return "", nil, nil
	}
	current := template.facts[0]
	teams := slices.DeleteFunc(slices.Clone(template.teams), func(facts claimTeamFacts) bool {
		return slices.Contains(current.Excluded, facts.Team)
	})
	if len(teams) == 0 {
		return "", nil, nil
	}
	q := claimSQL{dialect: template.dialect, policy: template.policy, overflow: template.overflow, queueDeadline: until}
	query, err := q.query(template.facts[:1], teams, template.rates, kinds, demand, template.now)
	return query, q.args, err
}

func nextClaimQueueDeadlineTx(ctx context.Context, tx *storeTx, template *claimSQL, demand UnitDemand, until time.Time) error {
	query, args, err := claimQueueDeadlineSQL(template, demand, until)
	if err != nil || query == "" {
		return err
	}
	return scanClaimWake(ctx, tx.QueryRowContext(ctx, query, args...))
}

func (q *claimSQL) queueLapsesSQL() string {
	timeout := q.number(q.at("waiting_group.value", "queue_timeout_ms"))
	lapse := `w.group_wait_started_at+CAST(` + timeout + ` AS NUMERIC)*1000000`
	group := `(SELECT MIN(` + lapse + `) FROM ` + q.array(q.at("w.execution", "concurrency"), "waiting_group") + `
 WHERE ` + timeout + `>0 AND ` + lapse + `>clock.now)`
	return `,queue_lapses(deadline) AS (
 SELECT CASE WHEN w.arrived>clock.now THEN w.arrived WHEN w.kind='node' THEN ` + group + ` END
 FROM available w CROSS JOIN clock
 ) SELECT MIN(deadline) FROM queue_lapses WHERE deadline<` + q.param(q.queueDeadline.UnixNano())
}
