package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

const (
	queueStateWaiting = "waiting"
	// QueueStateReady is a node any eligible runner may claim.
	QueueStateReady           = "ready"
	queueStateClaimed         = "claimed"
	queueStateRunning         = "running"
	queueStateApprovalPending = "approval_pending"
)

// QueueStates lists the persisted outstanding-job metric labels.
func QueueStates() []string {
	return []string{
		queueStateWaiting, QueueStateReady, queueStateClaimed,
		queueStateRunning, queueStateApprovalPending,
	}
}

type queueCounts [5]int

type queueCountRow interface {
	Scan(...any) error
}

func scanQueueCounts(row queueCountRow) (queueCounts, error) {
	var counts queueCounts
	err := row.Scan(&counts[0], &counts[1], &counts[2], &counts[3], &counts[4])
	return counts, err
}

func (counts queueCounts) byState() map[string]int {
	out := make(map[string]int, len(counts))
	for i, state := range QueueStates() {
		out[state] = counts[i]
	}
	return out
}

// CountNodesByQueueState reads the committed counts of unfinished jobs in active runs.
func (o *Operator) CountNodesByQueueState(ctx context.Context) (map[string]int, error) {
	var row queueCountRow
	if o.s.dialect == DialectPostgres {
		row = o.postgresQueueCounts(ctx)
	} else {
		row = o.s.queryRow(ctx, queueCountsQuery)
	}
	counts, err := scanQueueCounts(row)
	if err != nil {
		return nil, err
	}
	return counts.byState(), nil
}

func (o *Operator) postgresQueueCounts(ctx context.Context) queueCountRow {
	return o.s.queryRow(ctx, `SELECT
                    COALESCE(SUM(CASE WHEN status = ? AND ready_at IS NULL AND (claimed_by IS NULL OR claimed_by = '') THEN 1 ELSE 0 END), 0),
                    COALESCE(SUM(CASE WHEN status = ? AND ready_at IS NOT NULL
                                      AND (claimed_by IS NULL OR claimed_by = '') THEN 1 ELSE 0 END), 0),
                    COALESCE(SUM(CASE WHEN status = ? AND claimed_by IS NOT NULL
                                      AND claimed_by != '' THEN 1 ELSE 0 END), 0),
                    COALESCE(SUM(CASE WHEN status = ? THEN 1 ELSE 0 END), 0),
                    COALESCE(SUM(CASE WHEN status = ? THEN 1 ELSE 0 END), 0)
                   FROM nodes
                  WHERE `+nodeNotDone+` AND `+o.nodeRunActiveSQL("nodes."),
		nodeStatusPending, nodeStatusPending, nodeStatusPending, nodeStatusRunning, nodeStatusApprovalPending)
}

const queueCountsQuery = `SELECT waiting,ready,claimed,running,approval_pending FROM queue_state_counts WHERE singleton=1`

// RepairQueueStateCounts recounts the queue under the store's write lock and returns the correction, if any.
func (o *Operator) RepairQueueStateCounts(ctx context.Context) (map[string]int, error) {
	if o.s.dialect != DialectSQLite {
		return nil, nil
	}
	var delta queueCounts
	var repaired bool
	err := o.s.inTx(ctx, func(tx *storeTx) error {
		repaired = false
		actual, err := scanQueueCounts(tx.QueryRowContext(ctx, o.queueRecountQuery()))
		if err != nil {
			return err
		}
		before, err := scanQueueCounts(tx.QueryRowContext(ctx, queueCountsQuery))
		if !errors.Is(err, sql.ErrNoRows) && (err != nil || actual == before) {
			return err
		}
		delta = actual
		for i := range delta {
			delta[i] -= before[i]
		}
		_, err = tx.execContext(ctx, `INSERT INTO queue_state_counts(singleton,waiting,ready,claimed,running,approval_pending) VALUES(1,?,?,?,?,?)
ON CONFLICT(singleton) DO UPDATE SET (waiting,ready,claimed,running,approval_pending)=
(EXCLUDED.waiting,EXCLUDED.ready,EXCLUDED.claimed,EXCLUDED.running,EXCLUDED.approval_pending)`, actual[0], actual[1], actual[2], actual[3], actual[4])
		repaired = err == nil
		return err
	})
	if err != nil || !repaired {
		return nil, err
	}
	return delta.byState(), nil
}

func queueBucketSQL(alias string) string {
	return fmt.Sprintf(`CASE %s.status
 WHEN 'pending' THEN CASE WHEN COALESCE(%s.claimed_by,'')<>'' THEN 'claimed'
 WHEN %s.ready_at IS NOT NULL THEN 'ready' ELSE 'waiting' END
 WHEN 'running' THEN 'running' WHEN 'approval_pending' THEN 'approval_pending' ELSE '' END`, alias, alias, alias)
}

func queueBucketSums(source string) string {
	var fields []string
	for _, state := range QueueStates() {
		fields = append(fields, "COALESCE(SUM(weight) FILTER (WHERE bucket='"+state+"'),0) AS "+state)
	}
	return "SELECT " + strings.Join(fields, ",") + " FROM (" + source + ") queue_rows"
}

func (o *Operator) queueRecountQuery() string {
	return queueBucketSums("SELECT " + queueBucketSQL("n") + " AS bucket,CAST(1 AS BIGINT) AS weight FROM nodes n WHERE n." + nodeNotDone + " AND " + o.nodeRunActiveSQL("n."))
}
