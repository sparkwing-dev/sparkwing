package store

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

type commitSignal struct {
	// perf: stores that never wait on commits skip write detection and the mutex.
	tracking atomic.Bool
	mu       sync.Mutex
	next     chan struct{}
}

func (c *commitSignal) wait() <-chan struct{} {
	c.tracking.Store(true)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.next == nil {
		c.next = make(chan struct{})
	}
	return c.next
}

func (c *commitSignal) fire() {
	if !c.tracking.Load() {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.next != nil {
		close(c.next)
		c.next = nil
	}
}

// NextCommit returns a channel closed when a transaction that wrote commits after this call.
// It sees only this process's writes, and the store tracks commits only once it has been called.
func (s *Store) NextCommit() <-chan struct{} {
	return s.commits.wait()
}

// NextGroupWaitDeadline reports the earliest instant after the given one at which a
// waiting job's concurrency-group queue timeout lapses. The lapse may already
// be past. An empty team covers all teams.
func (s *Store) NextGroupWaitDeadline(ctx context.Context, team Team, after time.Time) (deadline time.Time, ok bool, err error) {
	if team == "" {
		return s.AsOperator().nextCloudGroupWaitDeadline(ctx, after)
	}
	return s.nextGroupWaitDeadline(ctx, after, `SELECT team,run_id,node_id FROM nodes WHERE `+groupWaitRows+` AND team=?`, team)
}

const groupWaitRows = `status='pending' AND ready_at IS NOT NULL AND claimed_by IS NULL AND capability_prefix='' AND cancel_requested_at IS NULL AND group_wait_started_at IS NOT NULL`

func (o *Operator) nextCloudGroupWaitDeadline(ctx context.Context, after time.Time) (time.Time, bool, error) {
	return o.s.nextGroupWaitDeadline(ctx, after, `SELECT team,run_id,node_id FROM nodes WHERE `+groupWaitRows)
}

func (s *Store) nextGroupWaitDeadline(ctx context.Context, after time.Time, query string, args ...any) (_ time.Time, _ bool, err error) {
	tx, err := s.beginSnapshotReadTx(ctx)
	if err != nil {
		return time.Time{}, false, err
	}
	defer func() { err = errors.Join(err, tx.Rollback()) }()
	rows, err := tx.queryContext(ctx, query, args...)
	if err != nil {
		return time.Time{}, false, err
	}
	type waitingJob struct {
		team Team
		ref  runspec.NodeRef
	}
	var jobs []waitingJob
	for rows.Next() {
		var job waitingJob
		if err := rows.Scan(&job.team, &job.ref.RunID, &job.ref.NodeID); err != nil {
			return time.Time{}, false, errors.Join(err, rows.Close())
		}
		jobs = append(jobs, job)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return time.Time{}, false, err
	}
	var earliest time.Time
	for _, job := range jobs {
		row, err := readNodeTx(ctx, tx, job.team, job.ref)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return time.Time{}, false, err
		}
		if row.GroupWaitStartedAt == nil {
			continue
		}
		for _, group := range row.Execution.Concurrency {
			if group.QueueTimeoutMS == nil || *group.QueueTimeoutMS <= 0 {
				continue
			}
			lapse := row.GroupWaitStartedAt.Add(time.Duration(*group.QueueTimeoutMS) * time.Millisecond)
			if lapse.After(after) && (earliest.IsZero() || lapse.Before(earliest)) {
				earliest = lapse
			}
		}
	}
	return earliest, !earliest.IsZero(), nil
}
