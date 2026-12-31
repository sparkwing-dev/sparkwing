package store

import (
	"path/filepath"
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

func TestSchemaUpgradeAddsClaimObserverIndexToVersion44(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	tenant, input, _ := intakeFixture(t, st)
	run, err := tenant.AdmitRun(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	RewindToSchema45ForTest(t, st)
	for _, statement := range []string{
		`DROP INDEX idx_capabilities_recent_claim_observation`,
		`UPDATE sparkwing_schema_version SET version=44, baseline_digest='50a203c84b6ea92553a672d9978970d4513360d914bc5e42459f531559c52d5e'`,
	} {
		if _, err := st.db.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	upgraded, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	assertClaimObserverIndex(t, upgraded)
	var runID, prefix string
	if err := upgraded.db.QueryRowContext(t.Context(), `SELECT id FROM runs WHERE id=?`, run.RunID).Scan(&runID); err != nil {
		t.Fatal(err)
	}
	if err := upgraded.db.QueryRowContext(t.Context(), `SELECT prefix FROM capabilities WHERE prefix='member'`).Scan(&prefix); err != nil {
		t.Fatal(err)
	}
}
