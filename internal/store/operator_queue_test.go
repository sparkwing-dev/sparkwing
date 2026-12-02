package store

import (
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

func TestOperatorQueueCountsReturnEveryEmptyState(t *testing.T) {
	s := newTestStore(t)
	got, err := s.AsOperator().CountNodesByQueueState(t.Context())
	if err != nil || len(got) != len(QueueStates()) {
		t.Fatalf("empty queue: %v, %v", got, err)
	}
	for _, state := range QueueStates() {
		if value, ok := got[state]; !ok || value != 0 {
			t.Fatalf("empty %s: %d, present=%t", state, value, ok)
		}
	}
}

func TestTenantPendingTriggersIgnoreForeignQueueProperty(t *testing.T) {
	s, _, _ := maintenanceStore(t)
	want := map[Team]int{"a": 0, "b": 0}
	random := rand.New(rand.NewPCG(618, 211))
	for i := range 64 {
		id := fmt.Sprintf("run-%d", i)
		maintenanceRun(t, s, id, i+1, runstate.RunPending)
		team := Team("a")
		if random.IntN(2) == 0 {
			team = "b"
			rewriteSchemaExec(t, s.db, `UPDATE runs SET team=? WHERE id=?`, team, id)
		}
		status := []string{"pending", "claimed", "done"}[random.IntN(3)]
		rewriteSchemaExec(t, s.db, `INSERT INTO triggers(team,id,unit_kind,available_at,created_at,needs_labels,prefers_labels) VALUES (?,?,'trigger',1,1,?,?)`, team, id, []byte(`[]`), []byte(`[]`))
		switch status {
		case "claimed":
			rewriteSchemaExec(t, s.db, `UPDATE triggers SET status='claimed',claimed_by='holder',capability_prefix='claim',generation=1,claimed_at=1,lease_expires_at=2 WHERE team=? AND id=?`, team, id)
		case "done":
			rewriteSchemaExec(t, s.db, `UPDATE triggers SET status='done',finished_at=1 WHERE team=? AND id=?`, team, id)
		}
		if status == "pending" {
			want[team]++
		}
		for _, team := range []Team{"a", "b"} {
			tenant, err := s.ForTeam(t.Context(), team)
			if err != nil {
				t.Fatal(err)
			}
			got, err := tenant.countPendingTriggers(t.Context())
			if err != nil || got != want[team] {
				t.Fatalf("%s backlog: %d, %v; want %d", team, got, err, want[team])
			}
		}
	}
}
