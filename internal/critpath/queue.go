package critpath

import (
	"context"
	"slices"
	"sync"
)

// MaxBypass limits how often a waiting job can yield to higher-ranked arrivals.
const MaxBypass = 64

// Queue grants a fixed number of slots to the highest-ranked waiters, oldest first on ties.
type Queue struct {
	mu      sync.Mutex
	free    int
	waiting []*waiter
}

type waiter struct {
	rank      int64
	remaining int
	ready     chan struct{}
}

// NewQueue creates a queue with width available slots.
func NewQueue(width int) *Queue { return &Queue{free: width} }

// Acquire takes one slot, waiting until a holder releases it if necessary.
func (q *Queue) Acquire(ctx context.Context, rank int64) error {
	q.mu.Lock()
	if err := context.Cause(ctx); err != nil {
		q.mu.Unlock()
		return err
	}
	if q.free > 0 {
		q.free--
		q.mu.Unlock()
		return nil
	}
	w := &waiter{rank: rank, remaining: MaxBypass + len(q.waiting), ready: make(chan struct{})}
	q.waiting = append(q.waiting, w)
	q.mu.Unlock()
	select {
	case <-w.ready:
		return nil
	case <-ctx.Done():
		q.mu.Lock()
		defer q.mu.Unlock()
		if i := slices.Index(q.waiting, w); i >= 0 {
			q.waiting = slices.Delete(q.waiting, i, i+1)
		} else {
			// safety: a concurrent release already handed this waiter a slot.
			q.release()
		}
		return context.Cause(ctx)
	}
}

// Release returns one acquired slot.
func (q *Queue) Release() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.release()
}

func (q *Queue) release() {
	if len(q.waiting) == 0 {
		q.free++
		return
	}
	best := 0
	for i, w := range q.waiting {
		if w.remaining <= 0 {
			best = i
			break
		}
		if w.rank > q.waiting[best].rank {
			best = i
		}
	}
	for _, w := range q.waiting[:best] {
		w.remaining--
	}
	close(q.waiting[best].ready)
	q.waiting = slices.Delete(q.waiting, best, best+1)
}
