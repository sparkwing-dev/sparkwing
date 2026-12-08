package store

import (
	"strings"
	"testing"
)

func TestOwnerRenewalChecksEachNodesOwnCapability(t *testing.T) {
	s := localRunnerStore(t)
	conn, err := s.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	plan := explainLines(t, conn, `EXPLAIN QUERY PLAN `+ownerNodeRenewalSQL, 1, 1, DefaultTeam, "run-build", "holder", 1, "owner-prefix", 1, 1)

	for line := range strings.SplitSeq(plan, "\n") {
		if strings.Contains(line, "SEARCH c USING") && strings.Contains(line, "prefix=?") {
			return
		}
	}
	t.Fatalf("renewing job leases must look up each capability by prefix; query plan:\n%s", plan)
}
