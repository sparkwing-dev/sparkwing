package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

func TestPendingLocalTriggersFiltersTheQueueAndHonorsDeadline(t *testing.T) {
	s, _, now := maintenanceStore(t)
	rewriteSchemaExec(t, s.db, "INSERT INTO teams(name,created_at,updated_at) VALUES ('default',1,1)")
	for i, tc := range []struct {
		id, team, kind string
		available      time.Time
	}{
		{"ready", "default", "trigger", now.Add(-time.Minute)},
		{"future", "default", "trigger", now.Add(time.Minute)},
		{"claimed", "default", "trigger", *now},
		{"cancelled", "default", "trigger", *now},
		{"plan", "default", "plan", *now},
		{"foreign", "a", "trigger", *now},
	} {
		maintenanceRun(t, s, tc.id, i+1, runstate.RunPending)
		rewriteSchemaExec(t, s.db, `UPDATE runs SET team=? WHERE id=?`, tc.team, tc.id)
		rewriteSchemaExec(t, s.db, `INSERT INTO triggers(team,id,unit_kind,available_at,created_at,needs_labels,prefers_labels) VALUES (?,?,?,?,1,?,?)`, tc.team, tc.id, tc.kind, tc.available.UnixNano(), []byte(`[]`), []byte(`[]`))
	}
	rewriteSchemaExec(t, s.db, `UPDATE triggers SET status='claimed',claimed_by='runner',capability_prefix='claim',generation=1,claimed_at=1,lease_expires_at=2 WHERE id='claimed'`)
	rewriteSchemaExec(t, s.db, `UPDATE triggers SET cancel_requested_at=1 WHERE id='cancelled'`)
	op := s.AsOperator()
	pending, err := op.PendingLocalTriggers(t.Context(), *now)
	if err != nil || len(pending) != 1 || !pending["ready"].Equal(now.Add(-time.Minute)) {
		t.Fatalf("pending triggers = %v, %v", pending, err)
	}
	ctx, cancel := context.WithDeadline(t.Context(), time.Unix(1, 0))
	defer cancel()
	if _, err := op.PendingLocalTriggers(ctx, *now); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired read: %v", err)
	}
}
