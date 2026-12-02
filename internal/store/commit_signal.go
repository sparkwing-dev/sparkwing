package store

import (
	"sync"
	"sync/atomic"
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
