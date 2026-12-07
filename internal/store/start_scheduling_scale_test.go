package store_test

import (
	"runtime"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
)

func TestPostgresHostedStartSchedulingReadsStayBounded(t *testing.T) {
	storetest.PostgresURL(t)
	measure := func(jobs int, validation string) (int64, uint64) {
		t.Helper()
		t.Setenv("SPARKWING_FULL_SCHEDULING_VALIDATION", validation)
		trace := &store.StatementTrace{}
		var before, after runtime.MemStats
		var statements int64
		traceJobLifecycle(t, trace, jobs, 0, func(step string) {
			switch step {
			case "capacity":
				trace.Take()
				runtime.ReadMemStats(&before)
			case "start":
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
		t.Fatal("hosted start cost grew with plan size or the full-scheduler control did not distinguish the paths")
	}
}
