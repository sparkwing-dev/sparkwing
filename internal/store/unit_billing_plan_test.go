package store

import (
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
)

func TestUnstartedBillingLookupSeeksItsRun(t *testing.T) {
	conn, err := authorityStore(t).db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	for name, plan := range map[string]string{
		"run":  explainLines(t, conn, "EXPLAIN QUERY PLAN "+unstartedBillingSQL, "a", "run"),
		"node": explainLines(t, conn, "EXPLAIN QUERY PLAN "+unstartedNodeBillingSQL, "a", "run", "job", capability.UnitNode),
	} {
		if !strings.Contains(plan, "team=? AND run_id=?") {
			t.Errorf("the %s lookup walks every award of its team:\n%s", name, plan)
		}
	}
}
