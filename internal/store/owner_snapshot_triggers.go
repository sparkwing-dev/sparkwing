package store

import (
	"context"
	"fmt"
	"strings"
)

// safety: owner-visible writes such as capacity waits and output publication bypass the
// event log. SQLite triggers stamp changes at the tables that own the data, in
// the same transaction, including writes outside storeTx. A lease-only renewal
// does not change the owner's scheduling view.
func installOwnerSnapshotTriggers(ctx context.Context, tx *storeTx) error {
	if tx.dialect != DialectSQLite {
		return nil
	}
	// perf: a covering lookup avoids traversing overflow pages for the sealed plan and spec.
	for _, query := range []string{
		`CREATE INDEX idx_runs_owner_snapshot_version ON runs(team,id,spec_hash,plan_hash,status,state_seq,state_digest,cancel_requested_at,cancel_reason)`,
		`CREATE INDEX idx_nodes_owner_placement_wait ON nodes(team,run_id,node_id) WHERE status='pending' AND claimed_by IS NULL AND cancel_requested_at IS NULL AND (ready_at IS NOT NULL OR group_wait_started_at IS NOT NULL)`,
		`CREATE INDEX idx_nodes_owner_claimed_projection ON nodes(team,run_id,owner_capability_prefix,node_id) WHERE owner_capability_prefix<>''`,
	} {
		if _, err := tx.execContext(ctx, query); err != nil {
			return err
		}
	}
	columns := strings.Fields("status outcome status_detail failure_reason claimed_by capability_prefix owner_capability_prefix generation attempt disruptions ready_at queue_started_at group_wait_started_at started_at finished_at cancel_requested_at cancel_reason state_seq state_digest state_actor expansion expansion_digest expansion_body expansion_registration execution_json spec_json spec_hash output_record manifest_record")
	identity := []string{"team", "run_id", "node_id"}
	topology := append(append([]string{}, identity...), "seq")
	for _, trigger := range []struct {
		name, operation, table, when, body string
	}{
		{"run_finished", "UPDATE OF finished_at", "runs", "OLD.finished_at IS NULL AND NEW.finished_at IS NOT NULL", snapshotClearFinishedRun()},
		{"node_insert", "INSERT", "nodes", "", snapshotTopologyWrite("NEW")},
		{"node_delete", "DELETE", "nodes", "", snapshotTopologyWrite("OLD") + snapshotStampDelete("OLD")},
		{"node_topology", "UPDATE OF " + strings.Join(topology, ","), "nodes", snapshotColumnsChanged(topology), snapshotTopologyWrite("OLD") + snapshotTopologyWrite("NEW") + snapshotStampDelete("OLD")},
		{"node_update", "UPDATE OF " + strings.Join(columns, ","), "nodes", snapshotColumnsChanged(columns) + " AND NOT " + snapshotColumnsChanged(topology), snapshotStampWrite("NEW")},
		{"attempt_insert", "INSERT", "node_attempts", "", snapshotStampWrite("NEW")},
		{"attempt_delete", "DELETE", "node_attempts", "", snapshotStampWrite("OLD")},
		{"attempt_update", "UPDATE OF generation,team,run_id,node_id", "node_attempts", snapshotColumnsChanged(append(identity, "generation")), snapshotStampWrite("OLD") + snapshotStampWrite("NEW")},
	} {
		when := ""
		if trigger.when != "" {
			when = " WHEN " + trigger.when
		}
		query := "CREATE TRIGGER owner_snapshot_" + trigger.name + " AFTER " + trigger.operation + " ON " + trigger.table + when + " BEGIN " + trigger.body + " END"
		if _, err := tx.execContext(ctx, query); err != nil {
			return fmt.Errorf("install owner snapshot trigger %s: %w", trigger.name, err)
		}
	}
	return nil
}

func snapshotColumnsChanged(columns []string) string {
	tests := make([]string, 0, len(columns))
	for _, column := range columns {
		tests = append(tests, "OLD."+column+" IS NOT NEW."+column)
	}
	return "(" + strings.Join(tests, " OR ") + ")"
}

func snapshotRunAdvance(row string, topology bool) string {
	update := "revision=revision+1"
	change := "0"
	if topology {
		update += ",topology=revision+1"
		change = "1"
	}
	// safety: finished runs can still receive job updates during retention.
	return strings.ReplaceAll(`INSERT INTO run_revisions(team,run_id,epoch,revision,topology)
		SELECT ROW.team,ROW.run_id,lower(hex(randomblob(16))),1,`+change+`
		WHERE EXISTS (SELECT 1 FROM runs WHERE team=ROW.team AND id=ROW.run_id AND finished_at IS NULL)
		ON CONFLICT(team,run_id) DO UPDATE SET `+update+`; `, "ROW.", row+".")
}

func snapshotClearFinishedRun() string {
	return `
	DELETE FROM node_revisions WHERE team=NEW.team AND run_id=NEW.id;
	DELETE FROM run_revisions WHERE team=NEW.team AND run_id=NEW.id;`
}

func snapshotTopologyWrite(row string) string {
	return snapshotRunAdvance(row, true)
}

func snapshotStampWrite(row string) string {
	return snapshotRunAdvance(row, false) + strings.ReplaceAll(`INSERT INTO node_revisions(team,run_id,node_id,revision)
		SELECT team,run_id,ROW.node_id,revision FROM run_revisions WHERE team=ROW.team AND run_id=ROW.run_id
		ON CONFLICT(team,run_id,node_id) DO UPDATE SET revision=excluded.revision; `, "ROW.", row+".")
}

func snapshotStampDelete(row string) string {
	return strings.ReplaceAll(`DELETE FROM node_revisions WHERE team=ROW.team AND run_id=ROW.run_id AND node_id=ROW.node_id; `, "ROW.", row+".")
}

func (o *Operator) upgradeOwnerSnapshotTriggers(ctx context.Context, tx *storeTx) error {
	if err := installOwnerSnapshotTriggers(ctx, tx); err != nil || tx.dialect != DialectSQLite {
		return err
	}
	_, err := tx.execContext(ctx, `INSERT INTO run_revisions(team,run_id,epoch,revision,topology)
		SELECT team,id,lower(hex(randomblob(16))),0,0 FROM runs WHERE finished_at IS NULL`)
	return err
}
