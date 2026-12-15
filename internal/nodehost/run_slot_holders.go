package nodehost

import (
	"context"
	"sync"
)

type runSlotHolders struct {
	suspend  func() func(context.Context)
	mu       sync.Mutex
	admitted int
	queued   int
	resume   func(context.Context)
}

type runSlotHoldersKey struct{}

type machineWaitSlotKey struct{}

// WithMachineWaitSlot lets a run give up its runner slot while every local job
// it has started waits for machine capacity. The hook releases the slot and
// returns the resume called when a job receives capacity. That resume must
// not block on the slot: a waiting job can hold a concurrency permit that the
// run now in the slot needs. A run hosted without this hook keeps its slot
// through machine waits.
func WithMachineWaitSlot(ctx context.Context, suspend func() func(context.Context)) context.Context {
	return context.WithValue(ctx, machineWaitSlotKey{}, suspend)
}

func withRunSlotHolders(ctx context.Context) context.Context {
	var holders *runSlotHolders
	if suspend, ok := ctx.Value(machineWaitSlotKey{}).(func() func(context.Context)); ok {
		holders = &runSlotHolders{suspend: suspend}
	}
	return context.WithValue(ctx, runSlotHoldersKey{}, holders)
}

func runSlotHoldersIn(ctx context.Context) *runSlotHolders {
	holders, _ := ctx.Value(runSlotHoldersKey{}).(*runSlotHolders)
	return holders
}

func (r *runSlotHolders) jobQueued(ctx context.Context)   { r.update(ctx, 1, 0) }
func (r *runSlotHolders) jobAdmitted(ctx context.Context) { r.update(ctx, 0, 1) }
func (r *runSlotHolders) jobReleased(ctx context.Context) { r.update(ctx, 0, -1) }

func (r *runSlotHolders) jobLeftQueue(ctx context.Context, admitted bool) {
	if admitted {
		r.update(ctx, -1, 1)
	} else {
		r.update(ctx, -1, 0)
	}
}

// safety: slot callbacks follow the same order as the job transitions; a late resume could otherwise undo a suspend.
func (r *runSlotHolders) update(ctx context.Context, queuedDelta, admittedDelta int) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.queued += queuedDelta
	r.admitted += admittedDelta
	waiting := r.queued > 0 && r.admitted == 0
	switch {
	case waiting && r.resume == nil:
		r.resume = r.suspend()
	case !waiting && r.resume != nil && ctx.Err() == nil:
		r.resume(ctx)
		r.resume = nil
		if ctx.Err() != nil {
			// safety: a cancellation racing slot acquisition leaves its result unknown. Release any acquired slot
			// and retain a fresh resume for the next live sibling.
			r.resume = r.suspend()
		}
	}
}
