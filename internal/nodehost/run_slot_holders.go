package nodehost

import (
	"context"
	"sync"
)

// runSlotHolders gives up a run's runner slot while every job of the run that wants the machine is queued for it, and
// takes the slot back when one is admitted, so a run waiting for cores leaves its slot to a run that can work.
type runSlotHolders struct {
	suspend  func() func(context.Context)
	mu       sync.Mutex
	admitted int
	queued   int
	resume   func(context.Context)
}

type runSlotHoldersKey struct{}

func withRunSlotHolders(ctx context.Context) context.Context {
	return context.WithValue(ctx, runSlotHoldersKey{}, &runSlotHolders{suspend: AwaitSlot(ctx)})
}

func runSlotHoldersIn(ctx context.Context) *runSlotHolders {
	holders, _ := ctx.Value(runSlotHoldersKey{}).(*runSlotHolders)
	return holders
}

func (r *runSlotHolders) jobQueued() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.queued++
	if r.admitted == 0 && r.resume == nil {
		r.resume = r.suspend()
	}
}

// jobLeftQueue records a queued job's admission, or its giving up when admitted is false, and takes the slot back when
// the run has a job admitted or none still queued.
func (r *runSlotHolders) jobLeftQueue(ctx context.Context, admitted bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.queued--
	if admitted {
		r.admitted++
	}
	var resume func(context.Context)
	if r.resume != nil && (r.admitted > 0 || r.queued == 0) {
		resume, r.resume = r.resume, nil
	}
	r.mu.Unlock()
	if resume != nil {
		resume(ctx)
	}
}

func (r *runSlotHolders) jobAdmitted() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.admitted++
}

func (r *runSlotHolders) jobReleased() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.admitted--
}
