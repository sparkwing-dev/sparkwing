package store_test

import (
	"runtime"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
)

func TestPostgresHostedStartSchedulingReadsStayBounded(t *testing.T) {
	testHostedSchedulingReadsStayBounded(t, "capacity", "start", 95)
}

func TestPostgresHostedCompletionSchedulingReadsStayBounded(t *testing.T) {
	testHostedSchedulingReadsStayBounded(t, "start", "completion", 101)
}

func testHostedSchedulingReadsStayBounded(t *testing.T, prior, target string, maxStatements int64) {
	t.Helper()
	storetest.PostgresURL(t)
	measure := func(jobs int, validation string) (int64, uint64, int) {
		t.Helper()
		t.Setenv("SPARKWING_BOUNDED_SCHEDULING", validation)
		var nodeRereads int
		trace := &store.StatementTrace{BeforeStatement: func(query string) {
			if strings.HasPrefix(query, "SELECT node_id,status,outcome,status_detail,") &&
				strings.Contains(query, "manifest_record") && strings.HasSuffix(query, "FROM nodes WHERE team=$1 AND run_id=$2 AND node_id=$3") {
				nodeRereads++
			}
		}}
		var before, after runtime.MemStats
		var statements int64
		var rereads int
		traceJobLifecycle(t, trace, jobs, 0, func(step string, _ *store.Store) {
			switch step {
			case prior:
				trace.Take()
				nodeRereads = 0
				runtime.ReadMemStats(&before)
			case target:
				runtime.ReadMemStats(&after)
				statements = trace.Take().Statements
				rereads = nodeRereads
			}
		})
		return statements, after.TotalAlloc - before.TotalAlloc, rereads
	}
	_, fullBytes, _ := measure(1000, "")
	smallStatements, smallBytes, smallRereads := measure(10, "1")
	largeStatements, largeBytes, largeRereads := measure(1000, "1")
	t.Logf("10 jobs: %d statements and %d bytes; 1,000 jobs: %d statements and %d bytes; full scheduler: %d bytes",
		smallStatements, smallBytes, largeStatements, largeBytes, fullBytes)
	if maxStatements != 0 && (smallStatements > maxStatements || largeStatements > maxStatements) {
		t.Errorf("%s used %d and %d statements, want at most %d", target, smallStatements, largeStatements, maxStatements)
	}
	// safety: The applied transition already returned the complete declaration. This
	// separate count catches rereads even if another statement is saved.
	if smallRereads != 0 || largeRereads != 0 {
		t.Errorf("%s reread the applied job %d and %d times", target, smallRereads, largeRereads)
	}
	const allocationTolerance = 256 << 10
	if largeStatements > smallStatements+2 || largeBytes > smallBytes+allocationTolerance || fullBytes <= largeBytes+allocationTolerance {
		t.Fatalf("hosted %s cost grew with plan size or the full-scheduler control did not distinguish the paths", target)
	}
}
