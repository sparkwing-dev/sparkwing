package store

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
)

func insertSettledAwards(t *testing.T, db *sql.DB, team string, count int) {
	t.Helper()
	for award := range count {
		rewriteSchemaExec(t, db, `INSERT INTO billing_awards(team,reservation_id,capability_prefix,run_id,node_id,generation,payer_team,metered,executor_class,billing_start,unit_kind,billing_unit,awarded_at,settled_at)
			VALUES(?,?,?,?,'job',1,?,0,'local','at_start','node','job',1,1)`,
			team, fmt.Sprintf("res-%d", award), fmt.Sprintf("cap-%s-%d", team, award), fmt.Sprintf("run-%d", award), team)
	}
}

func TestPlannerStatisticsPickTheIndexThatFitsTheData(t *testing.T) {
	s := authorityStore(t)
	insertSettledAwards(t, s.db, "a", 600)
	if err := s.AsOperator().RefreshPlannerStatistics(t.Context()); err != nil {
		t.Fatal(err)
	}
	conn, err := s.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	plan := explainLines(t, conn, "EXPLAIN QUERY PLAN "+unsettledTeamAwardsSQL, "a")
	if !strings.Contains(plan, "idx_billing_awards_unsettled") {
		t.Fatalf("a team's few unsettled awards are found by reading all of its awards:\n%s", plan)
	}
}

func TestPlannerStatisticsFollowATableThatGrows(t *testing.T) {
	s := authorityStore(t)
	awards := func() (recorded string) {
		t.Helper()
		if err := s.AsOperator().RefreshPlannerStatistics(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := s.db.QueryRowContext(t.Context(), `SELECT stat FROM sqlite_stat1 WHERE tbl='billing_awards' AND idx='sqlite_autoindex_billing_awards_1'`).Scan(&recorded); err != nil {
			t.Fatal(err)
		}
		return recorded
	}
	insertSettledAwards(t, s.db, "a", 20)
	small := awards()
	insertSettledAwards(t, s.db, "b", 2000)
	if grown := awards(); grown == small {
		t.Fatalf("statistics still describe the table before it grew a hundredfold: %s", grown)
	}
}
