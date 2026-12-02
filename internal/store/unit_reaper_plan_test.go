package store

import (
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

var planIndexName = regexp.MustCompile(`\b(idx_\w+|sqlite_autoindex_\w+)\b`)

func planIndexNames(plan string) []string {
	var names []string
	for line := range strings.SplitSeq(plan, "\n") {
		names = append(names, planIndexName.FindString(line))
	}
	return names
}

func TestExpiredApprovalSearchStartsFromUnresolvedApprovals(t *testing.T) {
	s := newTestStore(t)
	conn, err := s.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	plan := explainLines(t, conn, `EXPLAIN QUERY PLAN `+reaperClockQuery+expiredApprovalsQuery, time.Now().UnixNano())
	if got, want := slices.DeleteFunc(planIndexNames(plan), func(name string) bool { return name == "" }), []string{"idx_approvals_pending", "sqlite_autoindex_nodes_1"}; !slices.Equal(got, want) {
		t.Fatalf("approval search must read idx_approvals_pending and then each node by key, not scan nodes; indexes %q, plan:\n%s", got, plan)
	}
}

func TestReaperPlansAvoidScanningRetainedHistory(t *testing.T) {
	s := newTestStore(t)
	now := time.Now()
	rewriteSchemaExec(t, s.db, `WITH RECURSIVE
 seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<2000),
 kinds(kind,offset,status,cancel_at,wait_ns) AS (
  VALUES ('failed',0,'failed',NULL,0),('cancelled',2000,'cancelled',1,0),('wait',4000,'success',NULL,60000000000)
 )
INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,finished_at,cancel_requested_at,claim_wait_ns,log_retention_class,log_retention_days)
SELECT 'default',kind||'-'||i,offset+i,'ci',status,X'7B7D','hash',1,'gh:1','host','execute','account',1,2,cancel_at,wait_ns,'r30',30
FROM seq CROSS JOIN kinds`)
	rewriteSchemaExec(t, s.db, `INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,claim_wait_ns,log_retention_class,log_retention_days)
VALUES ('default','live',6001,'ci','running',X'7B7D','hash',1,'gh:1','host','execute','account',?,60000000000,'r30',30)`, now.UnixNano())
	rewriteSchemaExec(t, s.db, `INSERT INTO triggers(team,id,status,unit_kind,available_at,created_at,expires_at,finished_at,needs_labels,prefers_labels)
SELECT team,id,CASE WHEN finished_at IS NULL THEN 'pending' ELSE 'failed' END,'trigger',1,created_at,?,finished_at,X'5B5D',X'5B5D'
FROM runs WHERE id LIKE 'failed-%' OR id='live'`, now.Add(time.Hour).UnixNano())
	rewriteSchemaExec(t, s.db, `INSERT INTO nodes(team,run_id,node_id,status,outcome,finished_at,spec_json,execution_json)
SELECT team,id,'job',CASE WHEN finished_at IS NULL THEN 'pending' ELSE 'done' END,
CASE WHEN finished_at IS NULL THEN '' ELSE 'success' END,finished_at,X'7B7D',X'7B7D' FROM runs`)
	rewriteSchemaExec(t, s.db, `ANALYZE`)

	conn, err := s.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	for _, read := range []struct {
		name, query string
		args        []any
		bounded     []string
	}{
		{
			"expired units", reaperCandidateSQL(DialectSQLite, expiredUnitsQuery),
			[]any{now.UnixNano(), 100},
			[]string{"idx_runs_live", "idx_runs_due_queue", "idx_runs_reap_cancel", "idx_approvals_pending", "idx_eval_units_reap_active"},
		},
		{
			"unawaited children", s.AsOperator().unawaitedChildrenQuery(),
			[]any{100},
			[]string{"idx_runs_reap_children"},
		},
	} {
		t.Run(read.name, func(t *testing.T) {
			plan := explainLines(t, conn, `EXPLAIN QUERY PLAN `+read.query, read.args...)
			for line := range strings.SplitSeq(plan, "\n") {
				if !strings.HasPrefix(line, "SCAN ") {
					continue
				}
				source := strings.Fields(line)[1]
				if slices.Contains([]string{"CONSTANT", "reaper_clock", "hits", "candidates", "expired"}, source) {
					continue
				}
				if !slices.Contains(read.bounded, planIndexName.FindString(line)) {
					t.Fatalf("unbounded scan %q:\n%s", line, plan)
				}
			}
		})
	}
}
