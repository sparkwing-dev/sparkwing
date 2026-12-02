package store

import (
	"context"
	"fmt"
	"strings"
)

const queueCountTable = `CREATE TABLE IF NOT EXISTS queue_state_counts (
    singleton BIGINT NOT NULL PRIMARY KEY CHECK(singleton=1),
    waiting BIGINT NOT NULL,
    ready BIGINT NOT NULL,
    claimed BIGINT NOT NULL,
    running BIGINT NOT NULL,
    approval_pending BIGINT NOT NULL
)`

func installSQLiteQueue(ctx context.Context, tx *storeTx) error {
	if tx.dialect != DialectSQLite {
		return nil
	}
	for _, ddl := range []string{
		queueCountTable,
		`CREATE INDEX IF NOT EXISTS idx_nodes_due_queue ON nodes(team,run_id,queue_started_at) WHERE status='pending' AND claimed_by IS NULL AND queue_started_at IS NOT NULL`,
		`CREATE INDEX IF NOT EXISTS idx_runs_due_queue ON runs(team,id,claim_wait_ns,created_at) WHERE status IN ('pending','running') AND claim_wait_ns>0`,
	} {
		statement, err := translateSchema(ddl, tx.dialect)
		if err != nil {
			return err
		}
		if _, err := tx.execContext(ctx, statement); err != nil {
			return err
		}
	}
	return installQueueCounts(ctx, tx)
}

func installQueueCounts(ctx context.Context, tx *storeTx) error {
	if _, err := tx.execContext(ctx, `INSERT INTO queue_state_counts SELECT 1, totals.* FROM (`+tx.operator.queueRecountQuery()+`) totals WHERE TRUE ON CONFLICT(singleton) DO NOTHING`); err != nil {
		return err
	}
	oldNode := tx.operator.queueRowDelta("OLD", -1)
	newNode := tx.operator.queueRowDelta("NEW", 1)
	activity := "status IN ('pending','running')"
	for _, change := range []struct {
		name, event, when, source string
	}{
		{"queue_node_insert", "AFTER INSERT ON nodes", "NEW." + nodeNotDone, newNode},
		{"queue_node_delete", "AFTER DELETE ON nodes", "OLD." + nodeNotDone, oldNode},
		{
			"queue_node_update", "AFTER UPDATE OF status,ready_at,claimed_by,team,run_id ON nodes",
			"OLD.team<>NEW.team OR OLD.run_id<>NEW.run_id OR " + queueBucketSQL("OLD") + "<>" + queueBucketSQL("NEW"),
			oldNode + " UNION ALL " + newNode,
		},
		{
			"queue_run_update", "AFTER UPDATE OF status ON runs", "(OLD." + activity + ")<>(NEW." + activity + ")",
			tx.operator.queueRunDelta("CASE WHEN NEW." + activity + " THEN 1 ELSE -1 END"),
		},
		{"queue_run_delete", "BEFORE DELETE ON runs", "OLD." + activity, tx.operator.queueRunDelta("-1")},
	} {
		if err := installQueueCountTrigger(ctx, tx, change.name, change.event, change.when, queueBucketSums(change.source)); err != nil {
			return err
		}
	}
	return nil
}

func (o *Operator) queueRowDelta(row string, weight int) string {
	return fmt.Sprintf("SELECT %s AS bucket,CAST(%d AS BIGINT) AS weight WHERE %s", queueBucketSQL(row), weight, o.nodeRunActiveSQL(row+"."))
}

func (o *Operator) queueRunDelta(weight string) string {
	return "SELECT " + queueBucketSQL("n") + " AS bucket,CAST(" + weight + " AS BIGINT) AS weight FROM nodes n WHERE n.team=OLD.team AND n.run_id=OLD.id AND n." + nodeNotDone
}

func addQueueDeltaColumns(target, source string) string {
	var fields []string
	for _, state := range QueueStates() {
		fields = append(fields, state+"="+target+"."+state+"+"+source+"."+state)
	}
	return strings.Join(fields, ",")
}

func installQueueCountTrigger(ctx context.Context, tx *storeTx, name, event, when, sums string) error {
	query := "CREATE TRIGGER IF NOT EXISTS " + name + " " + event + " WHEN " + when + " BEGIN " +
		"UPDATE queue_state_counts SET " + addQueueDeltaColumns("queue_state_counts", "delta") + " FROM (" + sums +
		") delta WHERE singleton=1; END"
	_, err := tx.execContext(ctx, query)
	return err
}
