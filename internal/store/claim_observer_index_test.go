package store

import (
	"strings"
	"testing"
)

func TestClaimObserverLookupUsesRecentObservationIndex(t *testing.T) {
	assertClaimObserverIndex(t, localRunnerStore(t))
}

func assertClaimObserverIndex(t *testing.T, st *Store) {
	t.Helper()
	query, args := st.AsOperator().claimObserverLookup(1, "excluded", []string{string(DefaultTeam)})
	rows, err := st.db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if details := strings.Join(plan, "\n"); !strings.Contains(details, "SEARCH capabilities USING INDEX idx_capabilities_recent_claim_observation") {
		t.Fatalf("observer lookup scans the capability catalog:\n%s", details)
	}
}
