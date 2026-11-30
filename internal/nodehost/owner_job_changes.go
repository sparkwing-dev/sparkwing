package nodehost

import (
	"context"
	"errors"
	"sync"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

type ownerJobChanges struct {
	mu       sync.Mutex
	sequence map[runspec.NodeRef]int64
	changed  chan struct{}
}

func (c *ownerJobChanges) observe(nodes []runstate.NodeRow) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sequence == nil {
		c.sequence = make(map[runspec.NodeRef]int64, len(nodes))
	}
	advanced := false
	for _, node := range nodes {
		if node.StateSeq > c.sequence[node.Ref] {
			c.sequence[node.Ref] = node.StateSeq
			advanced = true
		}
	}
	if advanced {
		close(c.changed)
		c.changed = make(chan struct{})
	}
}

func (c *ownerJobChanges) wait(ctx context.Context, ref runspec.NodeRef, after int64) error {
	if ref.RunID == "" || ref.NodeID == "" || after < 0 {
		return errors.New("holder wait requires a node and nonnegative sequence")
	}
	for {
		c.mu.Lock()
		sequence, changed := c.sequence[ref], c.changed
		c.mu.Unlock()
		if err := context.Cause(ctx); err != nil {
			return err
		}
		if sequence > after {
			return nil
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-changed:
		}
	}
}
