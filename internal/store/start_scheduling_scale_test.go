package store_test

import (
	"runtime"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
)

func TestPostgresHostedStartSchedulingReadsStayBounded(t *testing.T) {
	testHostedSchedulingReadsStayBounded(t, "capacity", "start")
}

func TestPostgresHostedCompletionSchedulingReadsStayBounded(t *testing.T) {
	testHostedSchedulingReadsStayBounded(t, "start", "completion")
}

func testHostedSchedulingReadsStayBounded(t *testing.T, prior, target string) {
	t.Helper()
	storetest.PostgresURL(t)
	measure := func(jobs int, validation string) (int64, uint64) {
		t.Helper()
		t.Setenv("SPARKWING_FULL_SCHEDULING_VALIDATION", validation)
		trace := &store.StatementTrace{}
		var before, after runtime.MemStats
		var statements int64
		traceJobLifecycle(t, trace, jobs, 0, func(step string, _ *store.Store) {
			switch step {
			case prior:
				trace.Take()
				runtime.ReadMemStats(&before)
			case target:
				runtime.ReadMemStats(&after)
				statements = trace.Take().Statements
			}
		})
		return statements, after.TotalAlloc - before.TotalAlloc
	}
	_, fullBytes := measure(1000, "1")
	smallStatements, smallBytes := measure(10, "")
	largeStatements, largeBytes := measure(1000, "")
	t.Logf("10 jobs: %d statements and %d bytes; 1,000 jobs: %d statements and %d bytes; full scheduler: %d bytes",
		smallStatements, smallBytes, largeStatements, largeBytes, fullBytes)
	const allocationTolerance = 256 << 10
	if largeStatements > smallStatements+2 || largeBytes > smallBytes+allocationTolerance || fullBytes <= largeBytes+allocationTolerance {
		t.Fatalf("hosted %s cost grew with plan size or the full-scheduler control did not distinguish the paths", target)
	}
}
