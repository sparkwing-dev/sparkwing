package store

import (
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
)

func TestRunRevisionTracksOwnerVisibleWriteFamilies(t *testing.T) {
	tenant, _, _ := stateFixture(t)
	if err := tenant.s.inTx(t.Context(), func(tx *storeTx) error {
		if err := installOwnerSnapshotTriggers(t.Context(), tx); err != nil {
			return err
		}
		_, err := tx.execContext(t.Context(), `INSERT INTO run_revisions(team,run_id,epoch,revision,topology) SELECT team,id,lower(hex(randomblob(16))),0,0 FROM runs WHERE finished_at IS NULL`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		name, sql string
		changed   bool
	}{
		{"lease renewal", `UPDATE nodes SET lease_expires_at=lease_expires_at+1,last_heartbeat=2`, false},
		{"no-op lifecycle update", `UPDATE nodes SET status=status, state_seq=state_seq`, false},
		{"run report", `UPDATE runs SET annotation_count=annotation_count+1`, false},
		{"job report", `UPDATE nodes SET summary='report'`, false},
		{"release and queue clock", `UPDATE nodes SET ready_at=1,queue_started_at=1`, true},
		{"capacity wait", `UPDATE nodes SET group_wait_started_at=1`, true},
		{"capability rotation", `UPDATE nodes SET capability_prefix='rotated'`, true},
		{"debug pause", `UPDATE nodes SET status_detail='paused'`, true},
		{"debug resume", `UPDATE nodes SET status_detail=''`, true},
		{"open approval", `UPDATE nodes SET status='approval_pending',claimed_by=NULL,capability_prefix='',lease_expires_at=NULL`, true},
		{"resolve approval", `UPDATE nodes SET status='pending'`, true},
		{"cancellation", `UPDATE nodes SET cancel_requested_at=1,cancel_reason='cancelled'`, true},
		{"attempt count", `UPDATE node_attempts SET generation=generation+1`, true},
		{"attempt result", `UPDATE node_attempts SET finished_at=started_at,outcome='success'`, false},
		{"job settlement", `UPDATE nodes SET status='done',outcome='success',finished_at=2,claimed_by=NULL,capability_prefix='',lease_expires_at=NULL,state_seq=state_seq+1`, true},
		{"failure diagnostic", `UPDATE nodes SET failure_reason='failed'`, true},
		{"output publication", `UPDATE nodes SET output_record=x'7B7D',manifest_record=x'7B7D'`, true},
		{"expansion failure", `UPDATE nodes SET expansion='failed'`, true},
		{"expansion acceptance", `UPDATE nodes SET expansion='accepted',expansion_body=x'7B7D',expansion_digest='accepted'`, true},
		{"declaration amendment", `UPDATE nodes SET spec_hash='amended',execution_json=x'7B22636F726573223A327D'`, true},
		{"topology", `UPDATE nodes SET seq=seq+1`, true},
		{"attempt removal", `DELETE FROM node_attempts`, true},
		{"job removal", `DELETE FROM nodes`, true},
		{"job insertion", `INSERT INTO nodes(team,run_id,node_id,status,spec_json,execution_json) VALUES('a','run','new','pending',x'7B7D',x'7B7D')`, true},
	} {
		t.Run(step.name, func(t *testing.T) {
			before, err := scanRunRevision(tenant.s.db.QueryRowContext(t.Context(), runRevisionQuery, tenant.team, "run"))
			if err != nil || before.Epoch == "" {
				t.Fatalf("read revision: %+v, %v", before, err)
			}
			rewriteSchemaExec(t, tenant.s.db, step.sql)
			after, err := scanRunRevision(tenant.s.db.QueryRowContext(t.Context(), runRevisionQuery, tenant.team, "run"))
			if err != nil || after.Epoch != before.Epoch || (after.Number > before.Number) != step.changed {
				t.Fatalf("revision %+v after %+v, want changed=%t: %v", after, before, step.changed, err)
			}
		})
	}
}

func TestOwnerRowsRefusesAPreviousOwnersBaseline(t *testing.T) {
	s, demand := unitClaimFixture(t)
	tenant := &Tenant{s: s, team: "a"}
	if err := s.inTx(t.Context(), func(tx *storeTx) error {
		if err := installOwnerSnapshotTriggers(t.Context(), tx); err != nil {
			return err
		}
		_, err := tx.execContext(t.Context(), `INSERT INTO run_revisions(team,run_id,epoch,revision,topology) SELECT team,id,lower(hex(randomblob(16))),0,0 FROM runs WHERE finished_at IS NULL`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	demand.Target = &UnitRef{Kind: capability.UnitTrigger, RunID: "run"}
	claim := func() UnitClaim {
		t.Helper()
		award, err := s.AsOperator().ClaimUnit(t.Context(), demand)
		if err != nil {
			t.Fatal(err)
		}
		return award
	}
	first := claim()
	authority := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: first.Award.CapabilityPrefix}
	initial, err := tenant.ReadOwnerSnapshotRows(t.Context(), authority, "run", "", "", false)
	if err != nil || initial.Version == "" || len(initial.Snapshot.Nodes) != 1 {
		t.Fatalf("initial version %q: %v", initial.Version, err)
	}
	if err := s.ReleaseUnit(t.Context(), first, first.Award.CapabilityPrefix); err != nil {
		t.Fatal(err)
	}
	replacement := claim()
	authority.ID = replacement.Award.CapabilityPrefix
	got, err := tenant.ReadOwnerSnapshotRows(t.Context(), authority, "run", initial.Version, "", false)
	if err != nil || got.Delta || len(got.Snapshot.Nodes) != 1 || got.Version == initial.Version {
		t.Fatalf("replacement owner got delta=%t rows=%d version %q: %v", got.Delta, len(got.Snapshot.Nodes), got.Version, err)
	}
}

func TestOwnerRowTriggerCoversScannedColumns(t *testing.T) {
	tenant, _, _ := stateFixture(t)
	if err := tenant.s.inTx(t.Context(), func(tx *storeTx) error {
		return installOwnerSnapshotTriggers(t.Context(), tx)
	}); err != nil {
		t.Fatal(err)
	}
	db := tenant.s.db
	covered := map[string]bool{
		// safety: a lease renewal does not change the owner's scheduling projection.
		"lease_expires_at": true,
	}
	for _, trigger := range []string{"node_topology", "node_update"} {
		var query string
		if err := db.QueryRowContext(t.Context(), `SELECT sql FROM sqlite_master WHERE type='trigger' AND name=?`,
			"owner_snapshot_"+trigger).Scan(&query); err != nil {
			t.Fatal(err)
		}
		_, body, _ := strings.Cut(query, " UPDATE OF ")
		columns, _, _ := strings.Cut(body, " ON nodes ")
		for column := range strings.SplitSeq(columns, ",") {
			covered[column] = true
		}
	}
	rows, err := db.QueryContext(t.Context(), `SELECT `+nodeReadColumns+` FROM nodes LIMIT 0`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	for _, column := range columns {
		switch {
		case column == "COALESCE(claimed_by,'')":
			column = "claimed_by"
		case strings.HasPrefix(column, "(SELECT COUNT(*)-COUNT(DISTINCT generation) FROM node_attempts "):
			// safety: attempt membership and generation have their own triggers.
			continue
		}
		if !covered[column] {
			t.Errorf("scanned node column %q does not advance the revision", column)
		}
	}
}
