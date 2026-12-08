package store

import (
	"slices"
	"strings"
	"testing"
)

func TestRunnerInventorySearchesHeldLeasesAndRegisteredMachines(t *testing.T) {
	s := localRunnerStore(t)
	conn, err := s.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	plan := explainLines(t, conn, "EXPLAIN QUERY PLAN "+runnerAwardsSQL(s.dialect), DefaultTeam, 1, DefaultTeam, 1, DefaultTeam, 1, DefaultTeam, 1, 1)
	for _, lookup := range []string{
		"idx_nodes_claimed_lease (team=? AND lease_expires_at>?)",
		"idx_triggers_claimed_lease (team=? AND status=? AND lease_expires_at>?)",
		"idx_eval_units_claimed_lease (team=? AND lease_expires_at>?)",
	} {
		if !strings.Contains(plan, lookup) {
			t.Errorf("runner awards plan lacks %s:\n%s", lookup, plan)
		}
	}

	for table, key := range map[string]string{"c": "prefix=?", "r": "id=?"} {
		if !slices.ContainsFunc(strings.Split(plan, "\n"), func(line string) bool {
			return strings.HasPrefix(line, "SEARCH "+table+" ") && strings.Contains(line, key)
		}) {
			t.Errorf("runner awards plan lacks a lookup of %s by %s:\n%s", table, key, plan)
		}
	}

	plan = explainLines(t, conn, "EXPLAIN QUERY PLAN "+registeredAgentObservationsSQL, DefaultTeam, 1, 1)
	if !strings.Contains(plan, "idx_capabilities_runner_registration (team=?)") {
		t.Errorf("registration search reads outside the team's machine registrations:\n%s", plan)
	}
}
